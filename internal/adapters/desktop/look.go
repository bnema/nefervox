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

// maxImageBytes bounds the PNG sent to the model.
const maxImageBytes = 1 << 20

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
	factor         int // image pixel = factor frame pixels
}

// looker captures single windows and maps image areas back to logical
// coordinates. Calls never overlap.
type looker struct {
	c     Capturer
	frame capture.Frame
	img   image.RGBA
	buf   bytes.Buffer
	enc   png.Encoder
	sizes map[uint64]lookSize
}

// encoderBuffers keeps one PNG encoder buffer set for reuse across looks.
type encoderBuffers struct{ b *png.EncoderBuffer }

func (p *encoderBuffers) Get() *png.EncoderBuffer  { return p.b }
func (p *encoderBuffers) Put(b *png.EncoderBuffer) { p.b = b }

func newLooker(c Capturer) *looker {
	return &looker{
		c:     c,
		enc:   png.Encoder{CompressionLevel: png.BestSpeed, BufferPool: &encoderBuffers{}},
		sizes: make(map[uint64]lookSize),
	}
}

// startFactor is the smallest power-of-two downscale factor whose raw RGBA
// image is at most 4×maxImageBytes: a PNG rarely compresses screen content
// better than 4:1, so encoding larger images is wasted work.
func startFactor(w, h int) int {
	factor := 1
	for ceilDiv(w, factor)*ceilDiv(h, factor)*4 > 4*maxImageBytes {
		factor *= 2
	}
	return factor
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
	if l.frame.Width <= 0 || l.frame.Height <= 0 {
		return domain.ToolResult{}, fmt.Errorf("%w: empty window image", domain.ErrActionFailed)
	}
	for factor := startFactor(l.frame.Width, l.frame.Height); ; factor *= 2 {
		w, h := ceilDiv(l.frame.Width, factor), ceilDiv(l.frame.Height, factor)
		l.scaleFrame(factor, w, h)
		l.buf.Reset()
		if err := l.enc.Encode(&l.buf, &l.img); err != nil {
			return domain.ToolResult{}, fmt.Errorf("%w: encode window image: %v", domain.ErrActionFailed, err)
		}
		if l.buf.Len() <= maxImageBytes || (w == 1 && h == 1) {
			l.sizes[id] = lookSize{frameW: l.frame.Width, frameH: l.frame.Height, factor: factor}
			return domain.ToolResult{
				Text:  fmt.Sprintf("image of window %d attached (%dx%d px)", id, w, h),
				Image: bytes.Clone(l.buf.Bytes()),
			}, nil
		}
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
	switch {
	case ctx.Err() != nil && errors.Is(err, ctx.Err()):
		return err
	case errors.Is(err, capture.ErrGone):
		return domain.ErrStaleTarget
	case errors.Is(err, capture.ErrDenied):
		return fmt.Errorf("%w: capture not allowed: add nefervox to /etc/neferwl/capture-allow", domain.ErrActionFailed)
	case errors.Is(err, capture.ErrUnsupported):
		return fmt.Errorf("%w: window capture is not supported by the compositor", domain.ErrActionFailed)
	default:
		return fmt.Errorf("%w: window capture failed: %v", domain.ErrActionFailed, err)
	}
}

func ceilDiv(a, b int) int { return (a + b - 1) / b }

// scaleFrame writes the frame into l.img, averaging factor×factor blocks.
// The frame is little-endian argb8888 or xrgb8888 (bytes B, G, R, A).
func (l *looker) scaleFrame(factor, w, h int) {
	n := w * h * 4
	if cap(l.img.Pix) < n {
		l.img.Pix = make([]byte, n)
	}
	l.img.Pix, l.img.Stride, l.img.Rect = l.img.Pix[:n], w*4, image.Rect(0, 0, w, h)
	f := &l.frame
	opaque := f.Format == 1 // WL_SHM_FORMAT_XRGB8888
	for y := range h {
		y1 := min((y+1)*factor, f.Height)
		for x := range w {
			x1 := min((x+1)*factor, f.Width)
			var r, g, b, a, count int
			for sy := y * factor; sy < y1; sy++ {
				row := f.Pix[sy*f.Stride:]
				for sx := x * factor; sx < x1; sx++ {
					px := row[sx*4 : sx*4+4]
					b += int(px[0])
					g += int(px[1])
					r += int(px[2])
					if opaque {
						a += 0xff
					} else {
						a += int(px[3])
					}
					count++
				}
			}
			o := y*l.img.Stride + x*4
			l.img.Pix[o] = byte(r / count)
			l.img.Pix[o+1] = byte(g / count)
			l.img.Pix[o+2] = byte(b / count)
			l.img.Pix[o+3] = byte(a / count)
		}
	}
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
// inset = (rect.size − frame.size/scale)/2 per axis, px in frame pixels.
func mapArea(a domain.Rect, s lookSize, rect domain.Rect, scale float64) (domain.Rect, bool) {
	if scale <= 0 || math.IsNaN(scale) || math.IsInf(scale, 0) {
		scale = 1
	}
	f := float64(s.factor)
	axis := func(origin, size, frame, start, length int) (int, int, bool) {
		inset := (float64(size) - float64(frame)/scale) / 2
		lo := float64(origin) + inset + float64(start)*f/scale
		hi := float64(origin) + inset + float64(start+length)*f/scale
		lo = max(lo, float64(origin))
		hi = min(hi, float64(origin+size))
		a, b := int(math.Floor(lo)), int(math.Ceil(hi))
		return a, b - a, b > a
	}
	x, w, okX := axis(rect.X, rect.W, s.frameW, a.X, a.W)
	y, h, okY := axis(rect.Y, rect.H, s.frameH, a.Y, a.H)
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
