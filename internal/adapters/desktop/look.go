package desktop

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"image"
	"image/png"
	"math"
	"strconv"
	"strings"
	"sync"

	"bnema.dev/neferclient"
	"bnema.dev/neferclient/capture"

	"bnema.dev/nefervox/internal/domain"
)

// Look image limits. Vision models downscale larger images before reading
// them (Anthropic: long edge over 1568 px or more than ~1.15 megapixels;
// OpenAI scales to similar sizes), so sending more only costs bytes, and
// sending less loses detail the model could have used.
const (
	maxImageEdge   = 1568      // longest image side, pixels
	maxImagePixels = 1_150_000 // image area, pixels
	maxImageBytes  = 1 << 20   // encoded PNG size
	shrinkStep     = 0.85      // scale applied while the PNG is too large
)

// Capturer is the part of neferclient's toplevel capture that look uses.
// Calls never overlap.
type Capturer interface {
	// Toplevels returns the current toplevels. The slice is valid until the
	// next call.
	Toplevels(ctx context.Context) ([]capture.Toplevel, error)
	Capture(ctx context.Context, t capture.Toplevel, dst *capture.Frame) error
	Close() error
}

// lookSize records how the last image of a window maps to its frame.
type lookSize struct {
	frameW, frameH int // captured buffer pixels
	imageW, imageH int // image pixels sent to the model
}

// looker captures single windows and maps image areas back to logical
// coordinates. Calls never overlap.
type looker struct {
	c Capturer
	imageEncoder
	sizes map[uint64]lookSize
}

// imageEncoder owns the reusable frame and PNG encoding buffers.
type imageEncoder struct {
	frame capture.Frame
	img   image.RGBA
	buf   bytes.Buffer
	enc   png.Encoder
	xs    resampleAxis
	ys    resampleAxis
	acc   []float32
}

// encoderBuffers keeps one PNG encoder buffer set for reuse across looks.
type encoderBuffers struct{ b *png.EncoderBuffer }

func (p *encoderBuffers) Get() *png.EncoderBuffer  { return p.b }
func (p *encoderBuffers) Put(b *png.EncoderBuffer) { p.b = b }

func newLooker(c Capturer) *looker {
	return &looker{
		c:            c,
		imageEncoder: newImageEncoder(),
		sizes:        make(map[uint64]lookSize),
	}
}

func newImageEncoder() imageEncoder {
	return imageEncoder{enc: png.Encoder{CompressionLevel: png.BestSpeed, BufferPool: &encoderBuffers{}}}
}

// targetSize is the largest image size, never above the frame size, that fits
// maxImageEdge and maxImagePixels with the frame's aspect ratio.
func targetSize(w, h int) (int, int) {
	edge := float64(maxImageEdge) / float64(max(w, h))
	s := min(1, edge, math.Sqrt(float64(maxImagePixels)/(float64(w)*float64(h))))
	tw, th := scaledSize(w, h, s)
	if s == edge && s < 1 { // the edge binds: rounding must not lose a pixel
		if w >= h {
			tw = maxImageEdge
		} else {
			th = maxImageEdge
		}
	}
	for tw*th > maxImagePixels { // float rounding at the pixel budget
		if tw >= th {
			tw--
		} else {
			th--
		}
	}
	return tw, th
}

// scaledSize is w×h scaled by s, rounded down and at least 1×1.
func scaledSize(w, h int, s float64) (int, int) {
	return max(1, int(float64(w)*s)), max(1, int(float64(h)*s))
}

// look captures window id alone and returns a PNG of at most maxImageBytes.
func (l *looker) look(ctx context.Context, id uint64) (domain.ToolResult, error) {
	tops, err := l.c.Toplevels(ctx)
	if err != nil {
		return domain.ToolResult{}, captureError(ctx, err)
	}
	t, ok := findToplevel(tops, id)
	if !ok {
		return domain.ToolResult{}, domain.ErrStaleTarget
	}
	if err := l.c.Capture(ctx, t, &l.frame); err != nil {
		return domain.ToolResult{}, captureError(ctx, err)
	}
	fw, fh := l.frame.Width, l.frame.Height
	if fw <= 0 || fh <= 0 {
		return domain.ToolResult{}, fmt.Errorf("%w: empty window image", domain.ErrActionFailed)
	}
	w, h, png, err := l.encodeFrame()
	if err != nil {
		return domain.ToolResult{}, fmt.Errorf("%w: encode window image: %v", domain.ErrActionFailed, err)
	}
	l.sizes[id] = lookSize{frameW: fw, frameH: fh, imageW: w, imageH: h}
	return domain.ToolResult{Text: fmt.Sprintf("image of window %d attached (%dx%d px)", id, w, h), Image: png}, nil
}

// encodeFrame downsizes a nonempty frame to the image and PNG byte limits.
func (l *imageEncoder) encodeFrame() (int, int, []byte, error) {
	w, h := targetSize(l.frame.Width, l.frame.Height)
	for {
		l.scaleFrame(w, h)
		l.buf.Reset()
		if err := l.enc.Encode(&l.buf, &l.img); err != nil {
			return 0, 0, nil, err
		}
		if l.buf.Len() <= maxImageBytes || (w == 1 && h == 1) {
			return w, h, bytes.Clone(l.buf.Bytes()), nil
		}
		// Each side above 1 strictly shrinks, so the loop reaches 1x1.
		w, h = scaledSize(w, h, shrinkStep)
	}
}

// findToplevel matches the NeferWL identifier "neferwl-<id>-<gen>".
func findToplevel(tops []capture.Toplevel, id uint64) (capture.Toplevel, bool) {
	var buf [32]byte
	p := strconv.AppendUint(append(buf[:0], "neferwl-"...), id, 10)
	prefix := string(append(p, '-'))
	for _, t := range tops {
		if strings.HasPrefix(t.Identifier, prefix) {
			return t, true
		}
	}
	return capture.Toplevel{}, false
}

func captureError(ctx context.Context, err error) error {
	return captureErrorFor(ctx, err, "window")
}

func captureErrorFor(ctx context.Context, err error, subject string) error {
	switch {
	case ctx.Err() != nil && errors.Is(err, ctx.Err()):
		return err
	case errors.Is(err, capture.ErrGone):
		return domain.ErrStaleTarget
	case errors.Is(err, capture.ErrDenied):
		return fmt.Errorf("%w: capture not allowed: add nefervox to /etc/neferwl/capture-allow", domain.ErrActionFailed)
	case errors.Is(err, capture.ErrUnsupported):
		return fmt.Errorf("%w: %s capture is not supported by the compositor", domain.ErrActionFailed, subject)
	default:
		return fmt.Errorf("%w: %s capture failed: %v", domain.ErrActionFailed, subject, err)
	}
}

// set computes the area-average weights that shrink src pixels
// to dst pixels (dst <= src) along one axis. Output pixel i covers source
// interval [i·src/dst, (i+1)·src/dst); each source pixel weighs the length
// of its overlap with it, normalized so the weights of one output pixel sum
// to 1.
func (r *resampleAxis) set(src, dst int) {
	r.spans = r.spans[:0]
	r.weights = r.weights[:0]
	ratio := float64(src) / float64(dst)
	for i := range dst {
		a, b := float64(i)*ratio, min(float64(i+1)*ratio, float64(src))
		lo, hi := int(a), min(int(math.Ceil(b)), src)
		off := len(r.weights)
		for j := lo; j < hi; j++ {
			r.weights = append(r.weights, float32((min(float64(j+1), b)-max(float64(j), a))/ratio))
		}
		r.spans = append(r.spans, resampleSpan{lo: lo, off: off, n: hi - lo})
	}
}

// resampleAxis holds one axis's area-average weights, reused across looks.
type resampleAxis struct {
	spans   []resampleSpan
	weights []float32
}

// resampleSpan is the source pixels lo..lo+n-1 of one output pixel, weighted
// by weights[off:off+n].
type resampleSpan struct{ lo, off, n int }

// scaleFrame writes the frame into l.img resized to w×h (at most the frame
// size) by area averaging, which handles any ratio without aliasing.
// The frame is little-endian argb8888 or xrgb8888 (bytes B, G, R, A).
func (l *imageEncoder) scaleFrame(w, h int) {
	n := w * h * 4
	if cap(l.img.Pix) < n {
		l.img.Pix = make([]byte, n)
	}
	l.img.Pix, l.img.Stride, l.img.Rect = l.img.Pix[:n], w*4, image.Rect(0, 0, w, h)
	f := &l.frame
	opaque := f.Format == 1 // WL_SHM_FORMAT_XRGB8888
	l.xs.set(f.Width, w)
	l.ys.set(f.Height, h)
	if cap(l.acc) < w*4 {
		l.acc = make([]float32, w*4)
	}
	acc := l.acc[:w*4]
	for y, ys := range l.ys.spans {
		clear(acc)
		for k := range ys.n {
			wy := l.ys.weights[ys.off+k]
			row := f.Pix[(ys.lo+k)*f.Stride:]
			for x, xs := range l.xs.spans {
				var r, g, b, a float32
				for j := range xs.n {
					wx := l.xs.weights[xs.off+j]
					px := row[(xs.lo+j)*4 : (xs.lo+j)*4+4]
					b += wx * float32(px[0])
					g += wx * float32(px[1])
					r += wx * float32(px[2])
					if !opaque {
						a += wx * float32(px[3])
					}
				}
				o := acc[x*4 : x*4+4]
				o[0] += wy * r
				o[1] += wy * g
				o[2] += wy * b
				o[3] += wy * a
			}
		}
		out := l.img.Pix[y*l.img.Stride : y*l.img.Stride+w*4]
		for i, v := range acc {
			out[i] = channel(v)
		}
		if opaque {
			for i := 3; i < len(out); i += 4 {
				out[i] = 0xff
			}
		}
	}
}

// channel rounds an averaged channel value to a byte.
func channel(v float32) byte {
	return byte(min(max(v+0.5, 0), 255))
}

// area maps an area of the last image of window id to output-local logical
// coordinates. rect is the window's logical rect on its output and scale the
// output scale. The result is clamped to rect.
func (l *looker) area(id uint64, a, rect domain.Rect, scale float64) (domain.Rect, error) {
	s, ok := l.sizes[id]
	if !ok {
		return domain.Rect{}, fmt.Errorf("%w: call look on window %d before highlighting an area", domain.ErrActionFailed, id)
	}
	r, ok := mapArea(a, s, rect, scale)
	if !ok {
		return domain.Rect{}, fmt.Errorf("%w: area is outside window %d", domain.ErrActionFailed, id)
	}
	return r, nil
}

// mapArea applies logical = rect.origin + inset + px/scale with
// inset = (rect.size − frame.size/scale)/2 per axis, px in frame pixels:
// px = image px × frame.size/image.size.
func mapArea(a domain.Rect, s lookSize, rect domain.Rect, scale float64) (domain.Rect, bool) {
	if scale <= 0 || math.IsNaN(scale) || math.IsInf(scale, 0) {
		scale = 1
	}
	axis := func(origin, size, frame, img, start, length int) (int, int, bool) {
		inset := (float64(size) - float64(frame)/scale) / 2
		f := float64(frame) / float64(max(img, 1)) // frame pixels per image pixel
		lo := float64(origin) + inset + float64(start)*f/scale
		hi := float64(origin) + inset + float64(start+length)*f/scale
		lo = max(lo, float64(origin))
		hi = min(hi, float64(origin+size))
		a, b := int(math.Floor(lo)), int(math.Ceil(hi))
		return a, b - a, b > a
	}
	x, w, okX := axis(rect.X, rect.W, s.frameW, s.imageW, a.X, a.W)
	y, h, okY := axis(rect.Y, rect.H, s.frameH, s.imageH, a.Y, a.H)
	if !okX || !okY {
		return domain.Rect{}, false
	}
	return domain.Rect{X: x, Y: y, W: w, H: h}, true
}

// WaylandCapture captures toplevels over its own Wayland connection, opened
// on first use. Calls are serialized.
type WaylandCapture struct {
	display string

	mu   sync.Mutex
	conn *neferclient.Conn
	list *capture.Lister
	cp   *capture.Capturer
	view []capture.Toplevel
}

var _ Capturer = (*WaylandCapture)(nil)

// NewWaylandCapture uses display as neferclient.Connect does: "" selects
// $WAYLAND_DISPLAY.
func NewWaylandCapture(display string) *WaylandCapture { return &WaylandCapture{display: display} }

func (w *WaylandCapture) Toplevels(ctx context.Context) ([]capture.Toplevel, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if err := w.open(ctx); err != nil {
		return nil, err
	}
	err := w.conn.Roundtrip()
	if err == nil {
		err = w.conn.Dispatch(nil)
	}
	if err == nil {
		err = w.list.Dispatch()
	}
	if err != nil {
		return nil, errors.Join(err, w.reset())
	}
	w.view = append(w.view[:0], w.list.Toplevels()...)
	return w.view, nil
}

func (w *WaylandCapture) Capture(ctx context.Context, t capture.Toplevel, dst *capture.Frame) error {
	w.mu.Lock()
	defer w.mu.Unlock()
	if err := w.open(ctx); err != nil {
		return err
	}
	err := w.cp.Capture(ctx, t, dst)
	if err == nil || errors.Is(err, capture.ErrGone) || errors.Is(err, capture.ErrDenied) ||
		errors.Is(err, capture.ErrStopped) || ctx.Err() != nil {
		return err
	}
	return errors.Join(err, w.reset()) // transport failure: reconnect next time
}

func (w *WaylandCapture) Close() error {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.reset()
}

func (w *WaylandCapture) open(ctx context.Context) error {
	if w.conn != nil {
		return nil
	}
	conn, err := neferclient.Connect(ctx, w.display)
	if err != nil {
		return err
	}
	list, err := capture.NewLister(conn)
	if err != nil {
		return errors.Join(err, conn.Close())
	}
	cp, err := capture.NewCapturer(conn, list, nil)
	if err != nil {
		return errors.Join(err, list.Close(), conn.Close())
	}
	w.conn, w.list, w.cp = conn, list, cp
	return nil
}

func (w *WaylandCapture) reset() error {
	if w.conn == nil {
		return nil
	}
	err := errors.Join(w.cp.Close(), w.list.Close(), w.conn.Close())
	w.conn, w.list, w.cp, w.view = nil, nil, nil, w.view[:0]
	return err
}
