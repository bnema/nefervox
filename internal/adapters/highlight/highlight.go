// Package highlight draws click-through rings on named Wayland outputs.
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

const padding = 8

// Highlighter owns a dedicated Wayland connection on its worker goroutine.
type Highlighter struct {
	requests chan request
	cancel   context.CancelFunc
	done     chan struct{}
	err      error // published by closing done
}

type request struct {
	ctx   context.Context
	layer *neferclient.LayerConfig // nil clears the current surface
	label string
	reply chan error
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
	cfg, err := layer(region)
	if err != nil {
		return err
	}
	return h.send(ctx, &cfg, region.Label)
}

func (h *Highlighter) Clear() error { return h.send(context.Background(), nil, "") }

func (h *Highlighter) Close() error {
	h.cancel()
	<-h.done
	return h.err
}

func (h *Highlighter) send(ctx context.Context, cfg *neferclient.LayerConfig, label string) error {
	r := request{ctx: ctx, layer: cfg, label: label, reply: make(chan error, 1)}
	closed := func() error {
		if h.err == nil && cfg != nil {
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

func layer(h domain.Highlight) (neferclient.LayerConfig, error) {
	r := h.Rect
	if h.Output == "" || r.W <= 0 || r.H <= 0 || r.W > math.MaxInt32-2*padding || r.H > math.MaxInt32-2*padding ||
		r.X < math.MinInt32+padding || r.X > math.MaxInt32 || r.Y < math.MinInt32+padding || r.Y > math.MaxInt32 {
		return neferclient.LayerConfig{}, errors.New("highlight: invalid output or rectangle")
	}
	return neferclient.LayerConfig{
		Output: h.Output, Namespace: "nefervox-highlight", Level: neferclient.LayerOverlay,
		Anchors: neferclient.AnchorTop | neferclient.AnchorLeft, Keyboard: neferclient.KeyboardNone,
		ExclusiveZone: -1, InputRects: []neferclient.Rect{},
		Margin: [4]int32{int32(r.Y - padding), 0, 0, int32(r.X - padding)},
		Width:  int32(r.W + 2*padding), Height: int32(r.H + 2*padding),
	}, nil
}

type owner struct {
	neferclient.NopHandler
	closed neferclient.SurfaceID
}

func (o *owner) Closed(id neferclient.SurfaceID) { o.closed = id }

func run(ctx context.Context, display string, requests <-chan request) (err error) {
	var conn *neferclient.Conn
	var s *gui.Surface[string]
	var wake <-chan struct{}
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
	}()
	apply := func(r request) error {
		if err := r.ctx.Err(); err != nil {
			return err
		}
		if err := clear(); err != nil || r.layer == nil {
			return err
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
		surf, err := conn.NewLayerSurface(*r.layer)
		if err != nil {
			return fmt.Errorf("highlight: surface: %w", err)
		}
		s = gui.NewSurface(conn, surf, gui.Config{Renderer: nefergui.RendererConfig{Transparent: true}}, &r.label, view)
		router.Add(s)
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
		} else if err := s.Draw(); err != nil {
			return fmt.Errorf("highlight: draw: %w", err)
		}
	}
}

const (
	ringKey  = "ring"
	labelKey = "label"
)

func view(f *nefergui.Frame, label *string) {
	root := f.Root(nefergui.Inline("width:100%;height:100%;padding:8px"))
	ring := root.Box(nefergui.Key(ringKey), nefergui.Inline("width:100%;height:100%;border:4px solid #ffb300;border-radius:12px;align-items:flex-start"))
	if *label != "" {
		ring.Text(*label, nefergui.Key(labelKey), nefergui.Inline("background-color:#ffb300;color:#121214;border-radius:6px;padding:2px 6px;font-size:13px"))
	}
}
