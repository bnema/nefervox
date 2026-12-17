// Package gui draws the dictation pill as a wlr-layer-shell surface with
// NeferGUI, and an agent's summary as a speech bubble on a second layer
// surface next to the pill, sized to the whole text. The surfaces take no
// keyboard focus and no pointer input, so the window being dictated into
// keeps its focus.
package gui

import (
	"context"
	"errors"
	"fmt"
	"math"
	"strings"
	"sync"
	"time"

	"bnema.dev/neferclient"
	"bnema.dev/neferclient/gui"
	"bnema.dev/nefergui"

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
	// tailH is the height of the bubble's tail, from cssTail.
	tailH = 8
	// bubbleMaxH caps the bubble surface; a summary that long is not one.
	bubbleMaxH = 900
)

// Options places the overlay.
type Options struct {
	Top bool // top edge instead of bottom
}

// Overlay implements ports.Overlay. Show never blocks.
type Overlay struct {
	views  chan domain.View
	cancel context.CancelFunc
	done   chan struct{}
	err    error
	once   sync.Once
}

var _ ports.Overlay = (*Overlay)(nil)

// Start connects to the compositor and runs the overlay on its own
// goroutine. Failures are reported by Err; dictation goes on without it.
func Start(opts Options) *Overlay {
	ctx, cancel := context.WithCancel(context.Background())
	o := &Overlay{views: make(chan domain.View, 8), cancel: cancel, done: make(chan struct{})}
	go func() {
		defer close(o.done)
		o.err = run(ctx, opts, o.views)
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

// bubbleSize is the logical size of the bubble surface for m's summary:
// measured by r, or estimated generously when r is not built yet (the
// bubble then sits against the pill side of the surface).
func bubbleSize(r *nefergui.Renderer, m *model) (w, h int32, err error) {
	if r == nil {
		lines := 0
		for line := range strings.Lines(m.summary()) {
			// About 45 runes fit a 560px line at 15px; one more line
			// absorbs the wrap at word boundaries.
			lines += len([]rune(line))/45 + 2
		}
		h := 2*12 + lines*21 + bubbleSlide + tailH
		return bubbleMaxW, int32(min(h, bubbleMaxH)), nil
	}
	fw, fh, err := r.Measure(m, func(f *nefergui.Frame, m *model) { bubbleView(f, m, time.Time{}, false) }, bubbleMaxW)
	if err != nil {
		return 0, 0, fmt.Errorf("measure bubble: %w", err)
	}
	return int32(math.Ceil(fw)), int32(min(math.Ceil(fh), bubbleMaxH)), nil
}

// owner is the app handler behind the gui.Router; everything runs on run's
// goroutine. NopHandler drops Handler.Error: non-fatal event failures (an
// output that could not be bound, say) never stop the overlay.
type owner struct {
	neferclient.NopHandler
	id     neferclient.SurfaceID
	closed bool
	// bubble is the summary bubble's surface ID, zero without one;
	// bubbleClosed says the compositor closed it.
	bubble       neferclient.SurfaceID
	bubbleClosed bool
}

// Closed: the compositor closed a surface. Without the pill the overlay
// stops; without the bubble the summary is just not shown.
func (w *owner) Closed(id neferclient.SurfaceID) {
	switch id {
	case w.id:
		w.closed = true
	case w.bubble:
		w.bubbleClosed = true
	}
}

func viewNow(f *nefergui.Frame, m *model)   { view(f, m, time.Now()) }
func bubbleNow(f *nefergui.Frame, m *model) { bubbleView(f, m, time.Now(), true) }

// bubble owns the summary bubble's surface while a summary is shown.
type bubble struct {
	conn   *neferclient.Conn
	router *gui.Router
	w      *owner
	top    bool
	s      *gui.Surface[model]
	text   string // the summary s shows
}

// sync shows m's summary, if any, on a surface sized to it, replacing a
// bubble with another text and closing it once there is no summary.
func (b *bubble) sync(m *model, measure *nefergui.Renderer) error {
	text := m.summary()
	if b.s != nil && text == b.text {
		return nil
	}
	if err := b.close(); err != nil {
		return err
	}
	if text == "" {
		return nil
	}
	w, h, err := bubbleSize(measure, m)
	if err != nil {
		return fmt.Errorf("overlay: %w", err)
	}
	surf, err := b.conn.NewLayerSurface(bubbleLayer(b.top, w, h))
	if err != nil {
		return fmt.Errorf("overlay: bubble surface: %w", err)
	}
	m.bubbleAt = time.Time{}
	b.s = gui.NewSurface(b.conn, surf, gui.Config{Renderer: nefergui.RendererConfig{Transparent: true}}, m, bubbleNow)
	b.text = text
	b.w.bubble, b.w.bubbleClosed = b.s.ID(), false
	b.router.Add(b.s)
	return nil
}

// close removes the bubble's surface, if any.
func (b *bubble) close() error {
	if b.s == nil {
		return nil
	}
	b.router.Remove(b.s.ID())
	err := b.s.Close()
	b.s, b.text, b.w.bubble, b.w.bubbleClosed = nil, "", 0, false
	if err != nil {
		return fmt.Errorf("overlay: close bubble: %w", err)
	}
	return nil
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

// draw starts the bubble's slide once its renderer exists, then draws it.
func (b *bubble) draw(m *model, now time.Time) error {
	if b.s == nil {
		return nil
	}
	if b.w.bubbleClosed {
		return b.close()
	}
	if m.bubbleAt.IsZero() && b.s.Renderer() != nil {
		m.bubbleAt = now
		b.s.Invalidate()
	}
	if err := b.s.Draw(); err != nil {
		return fmt.Errorf("overlay: bubble: %w", err)
	}
	return nil
}

func run(ctx context.Context, opts Options, views <-chan domain.View) (err error) {
	conn, err := neferclient.Connect(ctx, "")
	if err != nil {
		if ctx.Err() != nil {
			return nil
		}
		return fmt.Errorf("overlay: connect: %w", err)
	}
	var s *gui.Surface[model]
	b := &bubble{conn: conn, top: opts.Top}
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
	m := newModel(opts.Top)
	// The input region stays the click-through one from the layer config.
	s = gui.NewSurface(conn, surf, gui.Config{Renderer: nefergui.RendererConfig{Transparent: true}}, m, viewNow)
	w := &owner{id: s.ID()}
	router := gui.NewRouter(w)
	router.Add(s)
	b.router, b.w = router, w

	ticker := time.NewTicker(tick)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return nil
		case <-conn.Wake():
			if err := conn.Dispatch(router); err != nil {
				return fmt.Errorf("overlay: dispatch: %w", err)
			}
		case v := <-views:
			m.set(v, time.Now())
			s.Invalidate()
			// The pill's renderer measures the bubble: it shares the
			// fonts and styles the bubble's renderer will have.
			if err := b.sync(m, s.Renderer()); err != nil {
				return err
			}
		case now := <-ticker.C:
			if m.animate(now) {
				s.Invalidate()
				if b.s != nil {
					b.s.Invalidate()
				}
			}
		case <-s.Wake():
		case <-s.Timer(): // a frame waits for the GPU
		case <-b.wake():
		case <-b.timer():
		}
		if w.closed {
			return nil
		}
		if err := s.Draw(); err != nil {
			return fmt.Errorf("overlay: %w", err)
		}
		if err := b.draw(m, time.Now()); err != nil {
			return err
		}
	}
}
