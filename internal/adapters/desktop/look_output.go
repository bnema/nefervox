package desktop

import (
	"context"
	"errors"
	"fmt"
	"sync"

	"bnema.dev/neferclient"
	"bnema.dev/neferclient/capture"

	"bnema.dev/nefervox/internal/domain"
)

type outputCapturer interface {
	// Outputs refreshes the output list. The slice is valid until the next call.
	Outputs(ctx context.Context) ([]neferclient.Output, error)
	// Capture selects an output by wl_output name. Unknown names yield ErrGone.
	Capture(ctx context.Context, name string, dst *capture.Frame) error
	Close() error
}

// WaylandOutputCapture captures screens over a dedicated Wayland connection.
// Calls are serialized and the connection is opened on first use.
type WaylandOutputCapture struct {
	display string
	mu      sync.Mutex
	conn    *neferclient.Conn
	cp      *capture.OutputCapturer
}

var _ outputCapturer = (*WaylandOutputCapture)(nil)

// NewWaylandOutputCapture requires an explicit display. An empty display is
// rejected on use, rather than falling back to the environment.
func NewWaylandOutputCapture(display string) *WaylandOutputCapture {
	return &WaylandOutputCapture{display: display}
}

func (w *WaylandOutputCapture) Outputs(ctx context.Context) ([]neferclient.Output, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if err := w.refresh(ctx); err != nil {
		return nil, err
	}
	return w.conn.Outputs(), nil
}

func (w *WaylandOutputCapture) Capture(ctx context.Context, name string, dst *capture.Frame) error {
	w.mu.Lock()
	defer w.mu.Unlock()
	if err := w.refresh(ctx); err != nil {
		return err
	}
	out, ok := findWaylandOutput(w.conn.Outputs(), name)
	if !ok {
		return capture.ErrGone
	}
	if w.cp == nil {
		cp, err := capture.NewOutputCapturer(w.conn, nil)
		if err != nil {
			return errors.Join(err, w.reset())
		}
		w.cp = cp
	}
	err := w.cp.Capture(ctx, out.Global, dst)
	switch {
	case err == nil, errors.Is(err, capture.ErrGone), errors.Is(err, capture.ErrDenied),
		errors.Is(err, capture.ErrStopped), errors.Is(err, capture.ErrUnsupported),
		ctx.Err() != nil && errors.Is(err, ctx.Err()):
		return err
	default:
		return errors.Join(err, w.reset())
	}
}

func (w *WaylandOutputCapture) refresh(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if w.conn == nil {
		if w.display == "" {
			return errors.New("an explicit Wayland display is required")
		}
		conn, err := neferclient.Connect(ctx, w.display)
		if err != nil {
			return err
		}
		w.conn = conn
	}
	conn := w.conn
	canceled := make(chan struct{})
	stop := context.AfterFunc(ctx, func() { _ = conn.Display().Close(); close(canceled) })
	err := conn.Roundtrip()
	if !stop() {
		<-canceled
		err = errors.Join(err, ctx.Err())
	}
	if err == nil {
		err = conn.Dispatch(nil)
	}
	if err != nil {
		return errors.Join(err, w.reset())
	}
	return nil
}

func (w *WaylandOutputCapture) Close() error {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.reset()
}

func (w *WaylandOutputCapture) reset() error {
	var err error
	if w.cp != nil {
		err = w.cp.Close()
		w.cp = nil
	}
	if w.conn != nil {
		err = errors.Join(err, w.conn.Close())
		w.conn = nil
	}
	return err
}

func findWaylandOutput(outputs []neferclient.Output, name string) (neferclient.Output, bool) {
	if name != "" {
		for _, out := range outputs {
			if out.Name == name {
				return out, true
			}
		}
	}
	return neferclient.Output{}, false
}

type lastLook struct {
	output                                             string
	frameW, frameH, imageW, imageH, logicalW, logicalH int
}

// outputLooker reuses image buffers and records the last successful look.
// Calls never overlap.
type outputLooker struct {
	c outputCapturer
	imageEncoder
	previous   lastLook
	frameValid bool // frame still holds the pixels of previous
}

func newOutputLooker(c outputCapturer) *outputLooker {
	return &outputLooker{c: c, imageEncoder: newImageEncoder()}
}

func (l *outputLooker) look(ctx context.Context, output string) (domain.ToolResult, error) {
	outputs, err := l.c.Outputs(ctx)
	if err != nil {
		return domain.ToolResult{}, captureErrorFor(ctx, err, "screen")
	}
	out, ok := findWaylandOutput(outputs, output)
	if !ok {
		return domain.ToolResult{}, domain.ErrStaleTarget
	}
	l.frameValid = false
	if err := l.c.Capture(ctx, output, &l.frame); err != nil {
		return domain.ToolResult{}, captureErrorFor(ctx, err, "screen")
	}
	fw, fh := l.frame.Width, l.frame.Height
	if fw <= 0 || fh <= 0 {
		return domain.ToolResult{}, fmt.Errorf("%w: empty screen image", domain.ErrActionFailed)
	}
	if rotated(fw, fh, int(out.LogicalWidth), int(out.LogicalHeight)) {
		return domain.ToolResult{}, fmt.Errorf("%w: rotated screens are not supported", domain.ErrActionFailed)
	}
	w, h, png, err := l.encodeFrame()
	if err != nil {
		return domain.ToolResult{}, fmt.Errorf("%w: encode screen image: %v", domain.ErrActionFailed, err)
	}
	l.frameValid = true
	l.previous = lastLook{output: output, frameW: fw, frameH: fh, imageW: w, imageH: h, logicalW: int(out.LogicalWidth), logicalH: int(out.LogicalHeight)}
	return domain.ToolResult{Text: fmt.Sprintf("image of screen %s attached (%dx%d px)", output, w, h), Image: png, ImageRole: domain.ImageLook}, nil
}

func (l *outputLooker) zoom(output string, area *domain.Rect) (domain.ToolResult, error) {
	s, ok := l.last()
	if !ok || !l.frameValid || s.output != output {
		return domain.ToolResult{}, fmt.Errorf("%w: look first", domain.ErrActionFailed)
	}
	if area == nil {
		return domain.ToolResult{}, domain.ErrBadToolCall
	}
	x, w, okX := logicalAxis(area.X, area.W, s.imageW, s.frameW)
	y, h, okY := logicalAxis(area.Y, area.H, s.imageH, s.frameH)
	if !okX || !okY {
		return domain.ToolResult{}, fmt.Errorf("%w: area is outside the image", domain.ErrActionFailed)
	}
	// Use a strided view of the captured pixels. Only the encoder's input
	// view changes; the native frame remains available for subsequent zooms.
	frame := l.frame
	defer func() { l.frame = frame }()
	l.frame.Width, l.frame.Height = w, h
	l.frame.Pix = frame.Pix[y*frame.Stride+x*4:]
	iw, ih, png, err := l.encodeFrame()
	if err != nil {
		return domain.ToolResult{}, fmt.Errorf("%w: encode zoom image: %v", domain.ErrActionFailed, err)
	}
	return domain.ToolResult{
		Text: fmt.Sprintf("zoom of %d,%d,%d,%d from the latest look (%d×%d px); coordinates in this image are not valid for click, scroll or highlight",
			area.X, area.Y, area.W, area.H, iw, ih),
		Image: png, ImageRole: domain.ImageZoom,
	}, nil
}

func (l *outputLooker) last() (lastLook, bool) { return l.previous, l.previous.output != "" }

func (l *outputLooker) toLogical(x, y, w, h int) (domain.Rect, bool) {
	s, ok := l.last()
	if !ok {
		return domain.Rect{}, false
	}
	lx, lw, okX := logicalAxis(x, w, s.imageW, s.logicalW)
	ly, lh, okY := logicalAxis(y, h, s.imageH, s.logicalH)
	if !okX || !okY {
		return domain.Rect{}, false
	}
	return domain.Rect{X: lx, Y: ly, W: lw, H: lh}, true
}

func logicalAxis(start, length, imageSize, logicalSize int) (int, int, bool) {
	if length <= 0 || start >= imageSize || logicalSize <= 0 || imageSize <= 0 {
		return 0, 0, false
	}
	// Clip in image space before scaling. Avoid overflow of start+length.
	end := imageSize
	if start < 0 || length < imageSize-start {
		end = min(imageSize, start+length)
	}
	lo := max(0, start)
	if end <= lo {
		return 0, 0, false
	}
	// Round outwards to keep coverage of any touched logical pixel.
	scale, div := int64(logicalSize), int64(imageSize)
	a := int(int64(lo) * scale / div)
	b := int((int64(end)*scale + div - 1) / div)
	return a, b - a, b > a
}

// rotated reports whether a captured buffer is turned a quarter relative to
// the output's logical size. The capture does not expose the buffer
// transform, and image coordinates map to logical ones only when both have
// the same orientation. Square outputs cannot be told apart and pass.
func rotated(frameW, frameH, logicalW, logicalH int) bool {
	if logicalW <= 0 || logicalH <= 0 {
		return false
	}
	return (frameW > frameH && logicalW < logicalH) || (frameW < frameH && logicalW > logicalH)
}
