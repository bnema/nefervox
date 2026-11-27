// Package gui draws the dictation pill as a wlr-layer-shell surface with
// NeferGUI. The surface takes no keyboard focus and no pointer input, so the
// window being dictated into keeps its focus.
package gui

import (
	"context"
	"errors"
	"fmt"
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

// owner is the app handler behind the gui.Router; everything runs on run's
// goroutine. NopHandler drops Handler.Error: non-fatal event failures (an
// output that could not be bound, say) never stop the overlay.
type owner struct {
	neferclient.NopHandler
	id     neferclient.SurfaceID
	closed bool
}

// Closed: the compositor closed the overlay's surface; the overlay just stops.
func (w *owner) Closed(id neferclient.SurfaceID) {
	if id == w.id {
		w.closed = true
	}
}

func viewNow(f *nefergui.Frame, m *model) { view(f, m, time.Now()) }

func run(ctx context.Context, opts Options, views <-chan domain.View) (err error) {
	conn, err := neferclient.Connect(ctx, "")
	if err != nil {
		if ctx.Err() != nil {
			return nil
		}
		return fmt.Errorf("overlay: connect: %w", err)
	}
	var s *gui.Surface[model]
	// Close the connection first (it drops every Wayland object and
	// descriptor watch), then free the renderer's GPU resources.
	defer func() {
		err = errors.Join(err, conn.Close())
		if s != nil {
			err = errors.Join(err, s.CloseAfterConn())
		}
	}()
	surf, err := conn.NewLayerSurface(layer(opts.Top))
	if err != nil {
		return fmt.Errorf("overlay: surface: %w", err)
	}
	m := newModel()
	// The input region stays the click-through one from the layer config.
	s = gui.NewSurface(conn, surf, gui.Config{Renderer: nefergui.RendererConfig{Transparent: true}}, m, viewNow)
	w := &owner{id: s.ID()}
	router := gui.NewRouter(w)
	router.Add(s)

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
		case now := <-ticker.C:
			if m.animate(now) {
				s.Invalidate()
			}
		case <-s.Wake():
		case <-s.Timer(): // a frame waits for the GPU
		}
		if w.closed {
			return nil
		}
		if err := s.Draw(); err != nil {
			return fmt.Errorf("overlay: %w", err)
		}
	}
}
