// Package highlight draws click-through rings on named Wayland outputs: a
// ring around the target with a clear gap, and the label as a callout pill
// outside the ring whose tail points at it.
package highlight

import (
	"context"
	"errors"
	"fmt"
	"math"
	"time"

	"bnema.dev/neferclient"
	"bnema.dev/neferclient/gui"
	"bnema.dev/nefergui"

	"bnema.dev/nefervox/internal/domain"
)

// Highlighter owns a dedicated Wayland connection on its worker goroutine.
type Highlighter struct {
	requests chan request
	cancel   context.CancelFunc
	done     chan struct{}
	err      error // published by closing done
}

type request struct {
	ctx    context.Context
	region *domain.Highlight // nil clears the current surface
	reply  chan error
}

var _ Surface = (*Highlighter)(nil)

// Start starts the worker. It connects on the first Show; an empty display
// selects the default Wayland display.
func Start(display string) *Highlighter {
	ctx, cancel := context.WithCancel(context.Background())
	h := &Highlighter{requests: make(chan request), cancel: cancel, done: make(chan struct{})}
	go func() {
		defer close(h.done)
		h.err = run(ctx, display, h.requests)
	}()
	return h
}

func (h *Highlighter) Show(ctx context.Context, region domain.Highlight) error {
	if err := validate(region); err != nil {
		return err
	}
	return h.send(ctx, &region)
}

func (h *Highlighter) Clear() error { return h.send(context.Background(), nil) }

func (h *Highlighter) Close() error {
	h.cancel()
	<-h.done
	return h.err
}

func (h *Highlighter) send(ctx context.Context, region *domain.Highlight) error {
	r := request{ctx: ctx, region: region, reply: make(chan error, 1)}
	closed := func() error {
		if h.err == nil && region != nil {
			return errors.New("highlight: closed")
		}
		return h.err
	}
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-h.done:
		return closed()
	case h.requests <- r:
	}
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-h.done:
		return closed()
	case err := <-r.reply:
		return err
	}
}

// maxCoord bounds every input coordinate and size, so that the surface
// geometry stays far inside int32.
const maxCoord = 1 << 24

func validate(h domain.Highlight) error {
	r := h.Rect
	inRange := func(v int) bool { return v >= -maxCoord && v <= maxCoord }
	if h.Output == "" || r.W <= 0 || r.H <= 0 || r.W > maxCoord || r.H > maxCoord || !inRange(r.X) || !inRange(r.Y) ||
		h.OutputW < 0 || h.OutputH < 0 || h.OutputW > maxCoord || h.OutputH > maxCoord {
		return errors.New("highlight: invalid output or rectangle")
	}
	return nil
}

const (
	// ringStroke is the ring's border width; ringInflate is the distance
	// from the target's edge to the ring's outer edge, so ringInflate -
	// ringStroke pixels stay clear between the target and the ring.
	ringStroke  = 3
	ringInflate = 6
	// A target under smallTarget on both sides gets a circle at least
	// minRing across, around its whole diagonal; any ring side is at least
	// minRing. Any other ring is a rounded rectangle whose radius is at most
	// ringInflate, so that its corners keep ringInflate - ringStroke pixels
	// clear of the target's corners too.
	smallTarget = 24
	minRing     = 32
	// clippedRadius rounds a ring clipped to the output's edge.
	clippedRadius = 4
	// The callout: a tail tailW wide and tailH high whose tip stays tailGap
	// from the ring, then the pill.
	tailW      = 12
	tailH      = 6
	tailGap    = 2
	pillRadius = 6
	// pillInset keeps the pill off the ring when it must sit inside it.
	pillInset = 4
)

const (
	cssRing = "border:%dpx solid #ffb300;border-radius:%dpx"
	cssTail = "width:0;height:0;border-left:%dpx solid transparent;border-right:%dpx solid transparent;" +
		"border-%s:%dpx solid #ffb300"
	cssCallout = "display:flex;flex-direction:row;align-items:flex-start;justify-content:%s"
)

// cssPill is the label: one line, never wrapped. flex-shrink:0 sizes it at
// its max-content width inside the callout row; the minimum width keeps the
// tail off the pill's round corners.
var cssPill = fmt.Sprintf("flex-shrink:0;min-width:%dpx;box-sizing:border-box;white-space:nowrap;"+
	"background-color:#ffb300;color:#121214;border-radius:%dpx;padding:4px 8px;font-size:13px;line-height:1.3",
	tailW+2*pillRadius, pillRadius)

// box is a rectangle in logical pixels.
type box struct{ X, Y, W, H int }

func (b box) right() int  { return b.X + b.W }
func (b box) bottom() int { return b.Y + b.H }

// model is what the surface draws, in surface-local logical pixels.
type model struct {
	Ring   box
	Radius int
	Label  string
	// Callout holds the pill, aligned in it by Justify: a pill narrower than
	// an estimated callout stays against the output edge it was shifted to.
	// The tail is placed for the estimated callout, so under a narrower pill
	// it may sit off the pill's centre or past its corner; the estimate
	// surface is replaced by a measured one before its first frame, so only
	// a failed remeasure shows it.
	Callout box
	Justify string
	// Tail is zero-sized when the pill sits inside the ring.
	Tail   box
	TailUp bool // the callout is below the ring
}

// plan lays out the ring around h's target and the label's callout, a pill
// of labelW x labelH (ignored without a label), on one layer surface.
func plan(h domain.Highlight, labelW, labelH int) (neferclient.LayerConfig, model) {
	ring, radius := ringBox(h)
	m := model{Ring: ring, Radius: radius, Label: h.Label}
	bounds := ring
	if h.Label != "" {
		m.Callout, m.Justify, m.Tail, m.TailUp = callout(ring, h.OutputW, h.OutputH, labelW, labelH)
		bounds = union(union(bounds, m.Callout), m.Tail)
	}
	shift := func(b *box) { b.X -= bounds.X; b.Y -= bounds.Y }
	shift(&m.Ring)
	shift(&m.Callout)
	shift(&m.Tail)
	return neferclient.LayerConfig{
		Output: h.Output, Namespace: "nefervox-highlight", Level: neferclient.LayerOverlay,
		Anchors: neferclient.AnchorTop | neferclient.AnchorLeft, Keyboard: neferclient.KeyboardNone,
		ExclusiveZone: -1, InputRects: []neferclient.Rect{},
		Margin: [4]int32{int32(bounds.Y), 0, 0, int32(bounds.X)},
		Width:  int32(bounds.W), Height: int32(bounds.H),
	}, m
}

// ringBox returns the ring's border box around h.Rect and its corner
// radius. The target's corners stay at least ringInflate - ringStroke
// pixels inside the ring's inner edge, except on a side clipped to the
// output: where the output size is known the ring is kept on it, so a
// target against the output's edge, or a window filling it, still shows a
// whole ring.
func ringBox(h domain.Highlight) (box, int) {
	t := h.Rect
	var b box
	var radius int
	if t.W < smallTarget && t.H < smallTarget {
		d := max(minRing, int(math.Ceil(math.Hypot(float64(t.W), float64(t.H))))+2*ringInflate)
		d += d & 1
		b, radius = box{t.X - (d-t.W)/2, t.Y - (d-t.H)/2, d, d}, d/2
	} else {
		b = box{t.X - ringInflate, t.Y - ringInflate, t.W + 2*ringInflate, t.H + 2*ringInflate}
		if b.W < minRing {
			b.X, b.W = t.X-(minRing-t.W)/2, minRing
		}
		if b.H < minRing {
			b.Y, b.H = t.Y-(minRing-t.H)/2, minRing
		}
		radius = min(ringInflate, b.W/2, b.H/2)
	}
	whole := b
	b.X, b.W = keepOn(b.X, b.W, h.OutputW)
	b.Y, b.H = keepOn(b.Y, b.H, h.OutputH)
	if b != whole {
		// A circle cut by the output's edge would cross the target: a
		// clipped ring hugs that edge with tight corners.
		radius = min(radius, clippedRadius)
	}
	return b, min(radius, b.W/2, b.H/2)
}

// keepOn clips the span [pos, pos+size) to [0, limit), unless limit is 0
// (unknown) or too little of it would remain to draw a ring.
func keepOn(pos, size, limit int) (int, int) {
	lo, hi := max(pos, 0), min(pos+size, limit)
	if limit <= 0 || hi-lo < 2*ringStroke+2 {
		return pos, size
	}
	return lo, hi - lo
}

// callout places the w x h pill below the ring, or above it when it would
// leave the output's bottom, shifted horizontally to stay on the output.
// The tail points from the pill at the ring. When the pill fits on neither
// side (a ring as tall as the output) it sits inside the ring against its
// bottom edge, without a tail, and inside its left and right edges when it
// is narrow enough.
func callout(ring box, outW, outH, w, h int) (c box, justify string, tail box, up bool) {
	cx := ring.X + ring.W/2
	c, justify = box{cx - w/2, 0, w, h}, "center"
	if c.X < 0 {
		c.X, justify = 0, "flex-start"
	} else if outW > 0 && c.right() > outW {
		c.X, justify = max(0, outW-w), "flex-end"
	}
	extent := tailGap + tailH + h
	switch {
	case outH <= 0 || ring.bottom()+extent <= outH:
		up = true
		tail = box{0, ring.bottom() + tailGap, tailW, tailH}
		c.Y = tail.bottom()
	case ring.Y-extent >= 0:
		c.Y = ring.Y - extent
		tail = box{0, c.bottom(), tailW, tailH}
	default:
		// Neither side fits (a ring filling the output): inside the ring,
		// against its bottom edge, without a tail.
		in := ringStroke + pillInset
		c.Y = max(0, min(ring.bottom(), outH)-in-h)
		if w <= ring.W-2*in {
			c.X = max(ring.X+in, min(c.X, ring.right()-in-w))
		}
		return c, justify, box{X: c.X, Y: c.Y}, false
	}
	tail.X = max(c.X+pillRadius, min(cx-tailW/2, c.right()-pillRadius-tailW))
	return c, justify, tail, up
}

func union(a, b box) box {
	if b.W == 0 && b.H == 0 {
		return a
	}
	x, y := min(a.X, b.X), min(a.Y, b.Y)
	return box{x, y, max(a.right(), b.right()) - x, max(a.bottom(), b.bottom()) - y}
}

// labelSize is the pill's logical size for label: measured by r, or
// estimated generously when there is no renderer yet or measuring fails.
// The view shrink-wraps the pill inside an estimated callout.
func labelSize(r *nefergui.Renderer, label string) (w, h int) {
	if r != nil {
		fw, fh, err := r.Measure(&label, pillView, 4096)
		if err == nil && fw > 0 && fh > 0 {
			return int(math.Ceil(fw)), int(math.Ceil(fh))
		}
	}
	// A 13px glyph is at most about 13px wide; a wide rune takes two.
	return 2*8 + 13*columns(label) + 2, 2*4 + 22
}

// columns counts s in text columns: CJK, Hangul, fullwidth forms and emoji
// (from U+2E80, and the Hangul Jamo block) take two.
func columns(s string) int {
	n := 0
	for _, r := range s {
		n++
		if r >= 0x2e80 || (r >= 0x1100 && r <= 0x115f) {
			n++
		}
	}
	return n
}

type owner struct {
	neferclient.NopHandler
	closed neferclient.SurfaceID
}

func (o *owner) Closed(id neferclient.SurfaceID) { o.closed = id }

func run(ctx context.Context, display string, requests <-chan request) (err error) {
	var conn *neferclient.Conn
	var s *gui.Surface[model]
	var wake <-chan struct{}
	// shown is the region on s; measured reports whether its label was
	// measured, not estimated.
	var shown domain.Highlight
	var measured bool
	// measure sizes labels before their surface exists. It is built once,
	// from the first surface's dmabuf feedback, and lives with conn.
	var measure *nefergui.Renderer
	var surf *neferclient.Surface
	o := &owner{}
	router := gui.NewRouter(o)
	clear := func() error {
		if s == nil {
			return nil
		}
		id := s.ID()
		err := s.Close()
		router.Remove(id)
		s = nil
		return err
	}
	defer func() {
		if conn != nil {
			err = errors.Join(err, conn.Close())
		}
		if s != nil {
			err = errors.Join(err, s.CloseAfterConn())
		}
		if measure != nil {
			err = errors.Join(err, measure.Close())
		}
	}()
	// open replaces s with a surface for region, its label measured by r
	// (nil estimates it).
	open := func(region domain.Highlight, r *nefergui.Renderer) error {
		w, h := 0, 0
		if region.Label != "" {
			w, h = labelSize(r, region.Label)
		}
		cfg, m := plan(region, w, h)
		if err := clear(); err != nil {
			return err
		}
		var err error
		if surf, err = conn.NewLayerSurface(cfg); err != nil {
			return fmt.Errorf("highlight: surface: %w", err)
		}
		s = gui.NewSurface(conn, surf, gui.Config{Renderer: base}, &m, view)
		router.Add(s)
		shown, measured = region, r != nil || region.Label == ""
		return nil
	}
	apply := func(r request) error {
		if err := r.ctx.Err(); err != nil {
			return err
		}
		if r.region == nil {
			return clear()
		}
		if conn == nil {
			dialCtx, cancel := context.WithCancel(r.ctx)
			stop := context.AfterFunc(ctx, cancel)
			defer cancel()
			defer stop()
			c, err := neferclient.Connect(dialCtx, display)
			if err != nil {
				return fmt.Errorf("highlight: connect: %w", err)
			}
			conn, wake = c, c.Wake()
		}
		if err := r.ctx.Err(); err != nil {
			return err
		}
		if err := open(*r.region, measure); err != nil {
			return err
		}
		if err := r.ctx.Err(); err != nil {
			return errors.Join(err, clear())
		}
		return nil
	}
	for {
		// Read the surface channels on every pass: the renderer replaces
		// them when it rebuilds.
		var draw <-chan struct{}
		var timer <-chan time.Time
		if s != nil {
			draw, timer = s.Wake(), s.Timer()
		}
		select {
		case <-ctx.Done():
			return nil
		case r := <-requests:
			r.reply <- apply(r)
		case <-wake:
			if err := conn.Dispatch(router); err != nil {
				return fmt.Errorf("highlight: dispatch: %w", err)
			}
		case <-draw:
		case <-timer:
		}
		if s == nil {
			continue
		}
		if s.ID() == o.closed {
			if err := clear(); err != nil {
				return err
			}
			continue
		}
		// Before the first frame of a label sized by estimate (no measuring
		// renderer yet), build the measuring renderer from this surface's
		// feedback and reopen the surface at the measured size.
		if !measured && s.Renderer() != nil {
			measured = true
			if measure == nil {
				// On failure the estimate stays: it is never smaller.
				measure, _ = nefergui.NewRenderer(gui.RendererConfig(surf.Feedback(), base))
			}
			if measure != nil {
				if err := open(shown, measure); err != nil {
					return err
				}
				continue
			}
		}
		if err := s.Draw(); err != nil {
			return fmt.Errorf("highlight: draw: %w", err)
		}
	}
}

// base configures every renderer: the surface is transparent outside the
// ring and the callout.
var base = nefergui.RendererConfig{Transparent: true}

const (
	ringKey    = "ring"
	tailKey    = "tail"
	calloutKey = "callout"
	labelKey   = "label"
)

func view(f *nefergui.Frame, m *model) {
	st := f.Root(nefergui.Inline("width:100%;height:100%")).Stack(nefergui.Inline("width:100%;height:100%"))
	st.Box(nefergui.Key(ringKey), nefergui.Inline(fmt.Sprintf(cssRing, ringStroke, m.Radius))).
		Rect(float64(m.Ring.X), float64(m.Ring.Y), float64(m.Ring.W), float64(m.Ring.H))
	if m.Label == "" {
		return
	}
	if m.Tail.W > 0 {
		side := "top" // pointing down at the ring below
		if m.TailUp {
			side = "bottom"
		}
		st.Box(nefergui.Key(tailKey), nefergui.Inline(fmt.Sprintf(cssTail, tailW/2, tailW/2, side, tailH))).
			Rect(float64(m.Tail.X), float64(m.Tail.Y), float64(m.Tail.W), float64(m.Tail.H))
	}
	c := st.Row(nefergui.Key(calloutKey), nefergui.Inline(fmt.Sprintf(cssCallout, m.Justify))).
		Rect(float64(m.Callout.X), float64(m.Callout.Y), float64(m.Callout.W), float64(m.Callout.H))
	pill(c, m.Label)
}

// pillView is the label alone, as Measure sizes it.
func pillView(f *nefergui.Frame, label *string) {
	pill(f.Root(nefergui.Inline("display:flex;flex-direction:row;align-items:flex-start")), *label)
}

func pill(n nefergui.Node, label string) {
	n.Text(label, nefergui.Key(labelKey), nefergui.Inline(cssPill))
}
