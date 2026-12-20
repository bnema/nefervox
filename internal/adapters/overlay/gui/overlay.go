// Package gui draws the dictation pill as a wlr-layer-shell surface with
// NeferGUI, and messages as a speech bubble on a second layer
// surface next to the pill, sized to the whole text. The surfaces take no
// keyboard focus and no pointer input, so the window being dictated into
// keeps its focus.
package gui

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"bnema.dev/neferclient"
	"bnema.dev/neferclient/gui"
	"bnema.dev/nefergui"
	"bnema.dev/zerowrap"

	"bnema.dev/nefervox/internal/domain"
	"bnema.dev/nefervox/internal/ports"
)

const (
	surfaceW = 560
	// surfaceH leaves room around the 40px pill for its drop shadow.
	surfaceH = 120
	margin   = 16
	tick     = 33 * time.Millisecond
	// sample is how often a level bar is added.
	sample = 60 * time.Millisecond
	// pillH is the pill's border box: 40px and its 2px border.
	pillH = 40 + 2*2
	// pillEdge is the distance from the screen edge to the far side of the
	// pill: the margin, then the shadow room and the pill centered in the
	// surface.
	pillEdge = margin + (surfaceH+pillH)/2
)

// Options configures the overlay.
type Options struct {
	Top bool // top edge instead of bottom
	// Display selects the Wayland socket; empty uses the normal Wayland environment.
	Display string
	// Log receives bubble failures, which never stop the pill; the zero
	// Logger discards.
	Log zerowrap.Logger
	// OnReportFrame is an optional nonblocking hook on the owner goroutine,
	// called when the compositor acknowledges the settled report frame.
	OnReportFrame func()
	// OnReportGeometry optionally receives the settled report surface width
	// on the owner goroutine when its frame callback arrives. It must not block.
	OnReportGeometry func(width int32)
}

// Overlay implements ports.Overlay. Show never blocks.
type Overlay struct {
	views     chan domain.View
	drain     chan struct{}
	cancel    context.CancelFunc
	done      chan struct{}
	err       error
	once      sync.Once
	reporting atomic.Bool
}

var _ ports.Overlay = (*Overlay)(nil)

// Start connects to the compositor and runs the overlay on its own
// goroutine. Failures are reported by Err; dictation goes on without it.
func Start(opts Options) *Overlay {
	ctx, cancel := context.WithCancel(context.Background())
	o := &Overlay{views: make(chan domain.View, 8), cancel: cancel, drain: make(chan struct{}, 1), done: make(chan struct{})}
	go func() {
		defer close(o.done)
		o.err = run(ctx, opts, o.views, o.drain, &o.reporting)
	}()
	return o
}

// Show replaces the shown state.
func (o *Overlay) Show(v domain.View) {
	for {
		select {
		case o.views <- v:
			return
		default:
			select { // drop the oldest pending state
			case <-o.views:
			default:
			}
		}
	}
}

// Drain asks the owner to finish queued views and exit after the stack clears.
func (o *Overlay) Drain() <-chan struct{} {
	select {
	case o.drain <- struct{}{}:
	default:
	}
	return o.done
}

// Reporting reports whether a persistent report is shown.
func (o *Overlay) Reporting() bool { return o.reporting.Load() }

// Close hides the overlay and waits for it to go away. A broken overlay
// never fails the dictation: its error is kept for Err.
func (o *Overlay) Close() error {
	o.once.Do(o.cancel)
	<-o.done
	return nil
}

// Err reports why the overlay could not be shown, after Close.
func (o *Overlay) Err() error {
	<-o.done
	return o.err
}

func layer(top bool) neferclient.LayerConfig {
	cfg := neferclient.LayerConfig{
		Namespace:     "nefervox",
		Level:         neferclient.LayerOverlay,
		Anchors:       neferclient.AnchorBottom,
		Keyboard:      neferclient.KeyboardNone,
		ExclusiveZone: -1,
		InputRects:    []neferclient.Rect{}, // click-through
		Width:         surfaceW,
		Height:        surfaceH,
		Margin:        [4]int32{0, 0, margin, 0},
	}
	if top {
		cfg.Anchors = neferclient.AnchorTop
		cfg.Margin = [4]int32{margin, 0, 0, 0}
	}
	return cfg
}

// bubbleLayer places the bubble surface of w by h logical pixels on the
// pill's edge, right past the pill. The bubble rises bubbleSlide away from
// the pill as it appears and rests there.
func bubbleLayer(top bool, w, h int32) neferclient.LayerConfig {
	cfg := layer(top)
	cfg.Namespace = "nefervox-bubble"
	cfg.Width, cfg.Height = w, h
	cfg.Margin = [4]int32{0, 0, pillEdge, 0}
	if top {
		cfg.Margin = [4]int32{pillEdge, 0, 0, 0}
	}
	return cfg
}

// estimateCard reserves room until the pill renderer can measure the card.
func estimateCard(msg bubbleMessage) bubbleBox {
	lines := 0
	for line := range strings.Lines(msg.text) {
		lines += columns(line)/32 + 2
	}
	if msg.title() != "" {
		lines++
	}
	return bubbleBox{bubbleMaxW, int32(24 + 2*bubbleBorder + 21*lines)}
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

// owner is the app handler behind the gui.Router; everything runs on run's
// goroutine. NopHandler drops Handler.Error: non-fatal event failures (an
// output that could not be bound, say) never stop the overlay.
type owner struct {
	neferclient.NopHandler
	id     neferclient.SurfaceID
	closed bool
	// bubble is the message bubble's surface ID, zero without one;
	// bubbleClosed says the compositor closed it.
	bubble           neferclient.SurfaceID
	bubbleClosed     bool
	reportFrame      bool
	onReportFrame    func()
	onReportGeometry func(int32)
	reportWidth      int32
}

// Closed: the compositor closed a surface. Without the pill the overlay
// stops; without the bubble the message is just not shown.
func (w *owner) Closed(id neferclient.SurfaceID) {
	switch id {
	case w.id:
		w.closed = true
	case w.bubble:
		w.bubbleClosed = true
	}
}

func (w *owner) Frame(id neferclient.SurfaceID) {
	if id == w.bubble && w.reportFrame {
		w.reportFrame = false
		if w.onReportFrame != nil {
			w.onReportFrame()
		}
		if w.onReportGeometry != nil {
			w.onReportGeometry(w.reportWidth)
		}
	}
}

func viewNow(f *nefergui.Frame, m *model) { view(f, m, time.Now()) }

// BubbleHost opens the bubble's layer surfaces, hosted on the overlay's
// connection and drawing the overlay's model.
type BubbleHost interface {
	Open(cfg neferclient.LayerConfig) (BubbleSurface, error)
}

// BubbleSurface is one hosted bubble surface; Close also stops hosting it.
type BubbleSurface interface {
	ID() neferclient.SurfaceID
	Renderer() *nefergui.Renderer
	Invalidate()
	Draw() error
	Wake() <-chan struct{}
	Timer() <-chan time.Time
	Close() error
	CloseAfterConn() error
}

// connHost is the BubbleHost of a live connection.
type connHost struct {
	owner  *owner
	conn   *neferclient.Conn
	router *gui.Router
	m      *model
	log    zerowrap.Logger
	styles string // stylesheet path, empty without one
}

func dismissReportAt(stack *messageStack, r *nefergui.Renderer, x, y float64, now time.Time) bool {
	id := stack.reportID()
	return id != 0 && r.HitWithin(x, y, closeKey(id)) && stack.dismissReport(id, now)
}

func (h *connHost) Open(cfg neferclient.LayerConfig) (BubbleSurface, error) {
	surf, err := h.conn.NewLayerSurface(cfg)
	if err != nil {
		return nil, err
	}
	var s *gui.Surface[model]
	cfgGUI := gui.Config{Renderer: nefergui.RendererConfig{Transparent: true, Styles: h.styles}, InputRegion: true,
		OnPointer: func(ev *neferclient.PointerEvent) bool {
			now := time.Now()
			if h.m.stack.reportID() == 0 {
				h.m.stack.hover(ev.Kind != neferclient.PointerLeave, now)
			}
			// The seat records BTN_LEFT's press serial before dispatching here.
			// Copy synchronously on the owner goroutine using that serial.
			const buttonLeft = 0x110
			if r := s.Renderer(); r != nil && ev.Kind == neferclient.PointerButton && ev.Button == buttonLeft && ev.Pressed {
				if dismissReportAt(&h.m.stack, r, ev.X, ev.Y, now) {
					return true
				}
				for _, e := range h.m.stack.entries {
					if r.HitWithin(ev.X, ev.Y, copyKey(e.id)) {
						if h.m.stack.copy(e.id, h.conn.Seat(), now, h.log) {
							s.Invalidate()
						}
						break
					}
				}
			}
			return h.m.stack.reportID() == 0 // Let the renderer handle report scrolling.
		},
	}
	s = gui.NewSurface(h.conn, surf, cfgGUI, h.m, func(f *nefergui.Frame, m *model) {
		width, _, scale := surf.Size()
		now := time.Now()
		m.layout.view(f, m, now, scale)
		if (h.owner.onReportFrame != nil || h.owner.onReportGeometry != nil) && len(m.stack.entries) != 0 {
			e := m.stack.entries[0]
			h.owner.reportWidth = width
			h.owner.reportFrame = e.message.kind == bubbleReport && now.Sub(e.enteredAt) >= bubbleIn
		}
	})
	h.router.Add(s)
	return &hosted{Surface: s, router: h.router}, nil
}

// hosted is a bubble surface the router feeds until Close.
type hosted struct {
	*gui.Surface[model]
	router *gui.Router
}

func (s *hosted) Close() error {
	s.router.Remove(s.ID())
	return s.Surface.Close()
}

// bubble owns the surface while a message is shown. Its
// failures are logged and close the bubble: the pill goes on without it.
type bubble struct {
	host          BubbleHost
	w             *owner
	m             *model
	top           bool
	log           zerowrap.Logger
	s             BubbleSurface
	width, height int32
	estimated     bool
	reportBox     bubbleBox
	surfaceReport uint64
}

func reportCaps(outputs []neferclient.Output) (w, maxH int32) {
	var width, height int32
	for _, o := range outputs {
		if o.LogicalWidth <= 0 || o.LogicalHeight <= 0 {
			continue
		}
		if width == 0 {
			width, height = o.LogicalWidth, o.LogicalHeight
		} else {
			width, height = min(width, o.LogicalWidth), min(height, o.LogicalHeight)
		}
	}
	if width == 0 {
		width, height = 1280, 720
	}
	return min(720, int32(int64(width)*45/100)), int32(int64(height) * 60 / 100)
}

func (b *bubble) reporting() bool { return b.s != nil && b.m.stack.reportID() != 0 }
func (b *bubble) drained(reportDismissed bool) bool {
	return !b.reporting() && (b.s == nil || reportDismissed)
}

// sync measures added entries and only replaces the layer when its size changes.
func (b *bubble) sync(measure *nefergui.Renderer, now time.Time) {
	stack := &b.m.stack
	stack.expire(now)
	if len(stack.entries) == 0 {
		b.close()
		return
	}
	if b.m.layout.icons == nil {
		b.m.layout.icons = make(iconCache)
	}
	if b.estimated && measure != nil {
		b.m.layout.boxes = nil
	}
	b.estimated = measure == nil
	boxes := make(map[uint64]bubbleBox, len(stack.entries))
	var w int32
	h := int32(stackGap)
	for _, e := range stack.entries {
		box, ok := b.m.layout.boxes[e.id]
		if !ok {
			if e.message.kind == bubbleReport {
				box = b.reportBox
			} else if measure == nil {
				box = estimateCard(e.message)
			} else {
				var err error
				box, err = measureCard(measure, e.message)
				if err != nil {
					b.fail("measure", err)
					return
				}
			}
		}
		boxes[e.id] = box
		w = max(w, box.w)
		h += box.h + stackGap
	}
	b.m.layout.boxes = boxes
	report := stack.reportID()
	// A replacement creates a new renderer and loses its scroll state. Keep
	// the report's surface while older cards expire; input rects still shrink.
	if b.s != nil && b.surfaceReport == report && (report != 0 || b.width == w && b.height == h) {
		return
	}
	b.close()
	s, err := b.host.Open(bubbleLayer(b.top, w, h))
	if err != nil {
		b.fail("open", err)
		return
	}
	b.s, b.width, b.height = s, w, h
	b.surfaceReport = report
	b.w.reportFrame = false
	b.w.bubble, b.w.bubbleClosed = s.ID(), false
	b.m.stack.hover(false, now)
}

// close removes the bubble's surface, if any.
func (b *bubble) close() {
	if b.s == nil {
		return
	}
	err := b.s.Close()
	b.s, b.w.bubble, b.w.bubbleClosed = nil, 0, false
	if err != nil {
		b.fail("close", err)
	}
}

// fail logs the bubble failure of step op (measure, open, draw or close)
// and closes the bubble. err names the type of the innermost error; error
// text may hold the message, so only debug lines carry it.
func (b *bubble) fail(op string, err error) {
	class := rootErrorClass(err)
	b.log.Warn().Str("component", "overlay").Str("op", op).Str("err", class).Msg("overlay bubble")
	b.log.Debug().Str("component", "overlay").Str("op", op).Str("err", class).Str("err_text", err.Error()).Msg("overlay bubble error detail")
	b.close()
}

// rootErrorClass names the type of err's innermost wrapped error.
func rootErrorClass(err error) string {
	for next := errors.Unwrap(err); next != nil; next = errors.Unwrap(err) {
		err = next
	}
	return domain.ErrorClass(err)
}

// nextFrame wakes at the next fade deadline or while a slide/fade is active.
func (b *bubble) nextFrame(now time.Time) time.Duration {
	if b.s == nil {
		return 0
	}
	var wait time.Duration
	for _, e := range b.m.stack.entries {
		if now.Sub(e.slideAt) < bubbleIn+tick {
			return tick
		}
		if d := e.copiedUntil.Sub(now); !e.copiedUntil.IsZero() {
			if d <= 0 {
				return time.Nanosecond
			}
			if wait == 0 || d < wait {
				wait = d
			}
		}
		if b.m.stack.paused.IsZero() && !e.fadeAt.IsZero() {
			d := e.fadeAt.Sub(now)
			if d <= 0 {
				return tick
			}
			if wait == 0 || d < wait {
				wait = d
			}
		}
	}
	return wait
}

// wake and timer are the bubble surface's channels; nil (never ready)
// without one.
func (b *bubble) wake() <-chan struct{} {
	if b.s == nil {
		return nil
	}
	return b.s.Wake()
}

func (b *bubble) timer() <-chan time.Time {
	if b.s == nil {
		return nil
	}
	return b.s.Timer()
}

// draw drops a bubble surface the compositor closed.
func (b *bubble) draw() {
	if b.s == nil {
		return
	}
	if b.w.bubbleClosed {
		b.close()
		return
	}
	if err := b.s.Draw(); err != nil {
		b.fail("draw", err)
	}
}

func run(ctx context.Context, opts Options, views <-chan domain.View, drain <-chan struct{}, reporting *atomic.Bool) (err error) {
	defer reporting.Store(false)
	conn, err := neferclient.Connect(ctx, opts.Display)
	if err != nil {
		if ctx.Err() != nil {
			return nil
		}
		return fmt.Errorf("overlay: connect: %w", err)
	}
	var s *gui.Surface[model]
	m := newModel(opts.Top)
	m.stack.log = opts.Log
	b := &bubble{m: m, top: opts.Top, log: opts.Log}
	// Closed last, after the renderers that may read it.
	styles := stylesheet(opts.Log)
	defer styles.close(opts.Log)
	defer func() {
		for _, e := range m.stack.entries {
			m.stack.removed(e, "overlay closed")
		}
	}()
	// Close the connection first (it drops every Wayland object and
	// descriptor watch), then free the renderers' GPU resources.
	defer func() {
		err = errors.Join(err, conn.Close())
		if s != nil {
			err = errors.Join(err, s.CloseAfterConn())
		}
		if b.s != nil {
			err = errors.Join(err, b.s.CloseAfterConn())
		}
	}()
	surf, err := conn.NewLayerSurface(layer(opts.Top))
	if err != nil {
		return fmt.Errorf("overlay: surface: %w", err)
	}
	// The input region stays the click-through one from the layer config.
	s = gui.NewSurface(conn, surf, gui.Config{Renderer: nefergui.RendererConfig{Transparent: true, Styles: styles.path}}, m, viewNow)
	w := &owner{id: s.ID(), onReportFrame: opts.OnReportFrame, onReportGeometry: opts.OnReportGeometry}
	router := gui.NewRouter(w)
	router.Add(s)
	b.host, b.w = &connHost{owner: w, conn: conn, router: router, m: m, log: opts.Log, styles: styles.path}, w

	show := func(v domain.View) {
		now := time.Now()
		previous := m.stack.reportID()
		m.set(v, now)
		if id := m.stack.reportID(); id != 0 && id != previous {
			w, h := reportCaps(conn.Outputs())
			b.reportBox = bubbleBox{w, h}
			m.stack.hover(false, now)
		}
		s.Invalidate()
		b.sync(s.Renderer(), now)
		reporting.Store(b.reporting())
		if b.s != nil {
			b.s.Invalidate()
		}
	}
	draining := false

	var frame frameClock
	defer frame.stop()
	for {
		now := time.Now()
		wait := b.nextFrame(now)
		switch m.v.Phase {
		case domain.PhaseRecording, domain.PhaseTranscribing, domain.PhaseWorking:
			if wait == 0 || wait > tick {
				wait = tick
			}
		}
		frameC := frame.arm(now, wait)
		reportDismissed := false
		select {
		case <-ctx.Done():
			return nil
		case <-conn.Wake():
			hadReport := m.stack.reportID() != 0
			if err := conn.Dispatch(router); err != nil {
				return fmt.Errorf("overlay: dispatch: %w", err)
			}
			reportDismissed = hadReport && m.stack.reportID() == 0
			if reportDismissed && !draining {
				b.sync(s.Renderer(), time.Now())
				if b.s != nil {
					b.s.Invalidate()
				}
			}
		case v := <-views:
			show(v)
		case <-drain:
			draining = true
			drain = nil
			// Show calls before Drain may still be queued.
		pending:
			for {
				select {
				case v := <-views:
					show(v)
				default:
					break pending
				}
			}
		case now := <-frameC:
			frame.fired()
			for i := range m.stack.entries {
				if !now.Before(m.stack.entries[i].copiedUntil) {
					m.stack.entries[i].copiedUntil = time.Time{}
				}
			}
			if m.animate(now) {
				s.Invalidate()
			}
			if b.s != nil {
				b.sync(s.Renderer(), now)
				if b.s != nil {
					b.s.Invalidate()
				}
			}
		case <-s.Wake():
		case <-s.Timer(): // a frame waits for the GPU
		case <-b.wake():
		case <-b.timer():
		}
		if w.closed || (draining && b.drained(reportDismissed)) {
			return nil
		}
		if err := s.Draw(); err != nil {
			return fmt.Errorf("overlay: %w", err)
		}
		if b.s != nil && b.estimated && s.Renderer() != nil {
			b.sync(s.Renderer(), time.Now())
			if b.s != nil {
				b.s.Invalidate()
			}
		}
		b.draw()
		reporting.Store(b.reporting())
		if draining && b.drained(reportDismissed) {
			return nil
		}
	}
}
