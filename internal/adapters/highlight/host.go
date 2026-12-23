package highlight

import (
	"context"
	"time"

	"bnema.dev/libnefer/gui"
	"bnema.dev/libnefer/gui/host"
	"bnema.dev/libnefer/wayland"
)

// LayerHost is the worker's Wayland connection: it opens layer surfaces
// that draw with draw and dispatches their events.
type LayerHost interface {
	Open(cfg wayland.LayerConfig, draw func(*gui.Frame)) (Layer, error)
	// Wake is ready when Dispatch has events to handle.
	Wake() <-chan struct{}
	Dispatch() error
	Close() error
}

// Layer is one hosted surface. Close also stops hosting it.
type Layer interface {
	// Renderer is nil until the surface is configured and has dmabuf
	// feedback.
	Renderer() *gui.Renderer
	Draw() error
	Wake() <-chan struct{}
	Timer() <-chan time.Time
	// Closed reports whether the compositor closed the surface.
	Closed() bool
	Close() error
	// CloseAfterConn frees the renderer once the host is closed.
	CloseAfterConn() error
}

// dial connects a LayerHost to display ("" for the default display).
func dial(ctx context.Context, display string) (LayerHost, error) {
	conn, err := wayland.Connect(ctx, display)
	if err != nil {
		return nil, err
	}
	o := &owner{}
	return &connHost{conn: conn, router: host.NewRouter(o), owner: o}, nil
}

type owner struct {
	wayland.NopHandler
	closed wayland.SurfaceID
}

func (o *owner) Closed(id wayland.SurfaceID) { o.closed = id }

// connHost is the LayerHost of a live connection.
type connHost struct {
	conn   *wayland.Conn
	router *host.Router
	owner  *owner
}

// drawing is a surface's model: the view it draws.
type drawing struct{ draw func(*gui.Frame) }

func drawView(f *gui.Frame, d *drawing) { d.draw(f) }

func (h *connHost) Open(cfg wayland.LayerConfig, draw func(*gui.Frame)) (Layer, error) {
	surf, err := h.conn.NewLayerSurface(cfg)
	if err != nil {
		return nil, err
	}
	s := host.NewSurface(h.conn, surf, host.Config{Renderer: base}, &drawing{draw}, drawView)
	h.router.Add(s)
	return &hosted{Surface: s, host: h}, nil
}

func (h *connHost) Wake() <-chan struct{} { return h.conn.Wake() }
func (h *connHost) Dispatch() error       { return h.conn.Dispatch(h.router) }
func (h *connHost) Close() error          { return h.conn.Close() }

// hosted is a surface the router feeds until Close.
type hosted struct {
	*host.Surface[drawing]
	host *connHost
}

func (s *hosted) Closed() bool { return s.host.owner.closed == s.ID() }

func (s *hosted) Close() error {
	s.host.router.Remove(s.ID())
	return s.Surface.Close()
}
