package desktop

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"sync"
	"time"

	ext "bnema.dev/go-wayland-bindings/client/extworkspace"
	"bnema.dev/go-wayland-bindings/client/wayland"
	wlr "bnema.dev/go-wayland-bindings/client/wlrforeigntoplevelmanagement"
	"bnema.dev/neferclient"
	"bnema.dev/wlturbo/wl"
	"bnema.dev/zerowrap"

	"bnema.dev/nefervox/internal/domain"
)

var errForeignToplevelUnavailable = errors.New("compositor lacks wlr-foreign-toplevel-management")

type wlRequest struct {
	ctx   context.Context
	apply func(*wlSession) error
	reply chan error
}

type wlClient struct {
	mu         sync.RWMutex
	snapshot   model
	changed    chan struct{}
	stop, lost chan struct{}
	once       sync.Once
	requests   chan wlRequest
	err        error // published by closing lost
}

func newWLClient(ctx context.Context, display string, log zerowrap.Logger) (*wlClient, error) {
	if display == "" {
		return nil, fmt.Errorf("%w: an explicit Wayland display is required", domain.ErrDesktopUnavailable)
	}
	c := &wlClient{changed: make(chan struct{}), stop: make(chan struct{}), lost: make(chan struct{}), requests: make(chan wlRequest)}
	ready := make(chan error, 1)
	go c.run(ctx, display, log.WithField(zerowrap.FieldComponent, "desktop-wayland"), ready)
	if err := <-ready; err != nil {
		<-c.lost
		return nil, errors.Join(err, c.err)
	}
	return c, nil
}

func (c *wlClient) Snapshot() model {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.snapshot.clone()
}

// Changed returns a broadcast for the next update. Subscribe before taking a
// snapshot to avoid missing updates between the two calls.
func (c *wlClient) Changed() <-chan struct{} {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.changed
}

// publish is called for every committed batch, so the focus sequence counts
// each focus change even when readers only see the last snapshot.
func (c *wlClient) publish(m model) {
	c.mu.Lock()
	defer c.mu.Unlock()
	m.focusSeq = c.snapshot.focusSeq
	if focusedID(m) != focusedID(c.snapshot) {
		m.focusSeq++
	}
	if reflect.DeepEqual(c.snapshot, m) {
		return
	}
	c.snapshot = m.clone()
	close(c.changed)
	c.changed = make(chan struct{})
}

func (c *wlClient) Lost() <-chan struct{} { return c.lost }

func (c *wlClient) Err() error {
	select {
	case <-c.lost:
		return c.err
	default:
		return nil
	}
}

func (c *wlClient) Shutdown() error {
	c.once.Do(func() { close(c.stop) })
	<-c.lost
	return c.err
}

func (c *wlClient) request(ctx context.Context, apply func(*wlSession) error) error {
	r := wlRequest{ctx: ctx, apply: apply, reply: make(chan error, 1)}
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-c.lost:
		return errors.Join(domain.ErrDesktopUnavailable, c.err)
	case c.requests <- r:
	}
	// Once accepted the owner always sends a reply, even if it is stopping.
	select {
	case <-ctx.Done():
		return ctx.Err()
	case err := <-r.reply:
		return err
	}
}

func (c *wlClient) windowRequest(ctx context.Context, id uint64, apply func(*wlSession, *wlr.ForeignToplevelHandle) error) error {
	return c.request(ctx, func(s *wlSession) error {
		h := s.windows[id]
		if _, ok := s.builder.current.Window(id); !ok || h == nil {
			return domain.ErrStaleTarget
		}
		if err := apply(s, h); err != nil {
			return fmt.Errorf("%w: %w", domain.ErrActionFailed, err)
		}
		return nil
	})
}

func (c *wlClient) Activate(ctx context.Context, id uint64) error {
	return c.windowRequest(ctx, id, func(s *wlSession, h *wlr.ForeignToplevelHandle) error { return h.Activate(s.seat) })
}
func (c *wlClient) Close(ctx context.Context, id uint64) error {
	return c.windowRequest(ctx, id, func(_ *wlSession, h *wlr.ForeignToplevelHandle) error { return h.Close() })
}
func (c *wlClient) SetFullscreen(ctx context.Context, id uint64, on bool) error {
	return c.windowRequest(ctx, id, func(_ *wlSession, h *wlr.ForeignToplevelHandle) error {
		if on {
			return h.SetFullscreen(nil)
		}
		return h.UnsetFullscreen()
	})
}
func (c *wlClient) ActivateWorkspace(ctx context.Context, output string, n int) error {
	return c.request(ctx, func(s *wlSession) error {
		if s.workspaces == nil {
			return fmt.Errorf("%w: compositor lacks ext-workspace", domain.ErrActionFailed)
		}
		id, ok := s.builder.workspaceTarget(s.outputs, output, n)
		h := s.workspaceHandles[id]
		if !ok || h == nil {
			return domain.ErrStaleTarget
		}
		if err := h.Activate(); err != nil {
			return fmt.Errorf("%w: activate workspace: %w", domain.ErrActionFailed, err)
		}
		if err := s.workspaces.Commit(); err != nil {
			return fmt.Errorf("%w: commit workspace activation: %w", domain.ErrActionFailed, err)
		}
		return nil
	})
}

// wlSession is owner-only except enqueue. Generated handlers run on the
// protocol reader (or inside Roundtrip); they enqueue events, never query
// Conn or send requests. Destructors run after the owner applies the events.
type wlSession struct {
	conn                                *neferclient.Conn
	builder                             *modelBuilder
	client                              *wlClient
	windows                             map[uint64]*wlr.ForeignToplevelHandle
	workspaceHandles                    map[uint32]*ext.ExtWorkspaceHandle
	toplevels                           *wlr.ForeignToplevelManager
	workspaces                          *ext.ExtWorkspaceManager
	seat                                *wayland.Seat
	outputs                             map[uint32]outInfo
	toplevelFinished, workspaceFinished bool
	cleanup                             []func() error

	mu      sync.Mutex
	pending []func()
	wake    chan struct{}
}

func (s *wlSession) enqueue(f func()) {
	s.mu.Lock()
	s.pending = append(s.pending, f)
	s.mu.Unlock()
	select {
	case s.wake <- struct{}{}:
	default:
	}
}

func (s *wlSession) sync() error {
	// Take the event batch before Dispatch: preceding wl_output descriptions
	// are already queued in Conn when the corresponding foreign event arrives.
	s.mu.Lock()
	events := s.pending
	s.pending = nil
	s.mu.Unlock()
	if err := s.conn.Dispatch(nil); err != nil {
		return err
	}
	// Membership events carry object IDs, not registry global names.
	s.outputs = make(map[uint32]outInfo)
	for _, o := range s.conn.Outputs() {
		if p := s.conn.OutputProxy(o.Global); p != nil {
			s.outputs[p.ID()] = outInfo{Name: o.Name, LogicalW: int(o.LogicalWidth), LogicalH: int(o.LogicalHeight)}
		}
	}
	for _, event := range events {
		event()
	}
	s.publish()
	var err error
	for _, destroy := range s.cleanup {
		err = errors.Join(err, destroy())
	}
	s.cleanup = nil
	if s.toplevelFinished {
		err = errors.Join(err, errors.New("foreign toplevel manager finished"))
	}
	if s.workspaceFinished {
		err = errors.Join(err, errors.New("ext-workspace manager finished"))
	}
	return err
}

func (s *wlSession) publish() {
	s.builder.updateOutputs(s.outputs)
	s.client.publish(s.builder.current)
}

func (c *wlClient) run(ctx context.Context, display string, log zerowrap.Logger, ready chan<- error) {
	defer close(c.lost)
	conn, err := neferclient.Connect(ctx, display)
	if err != nil {
		ready <- fmt.Errorf("%w: connect: %w", domain.ErrDesktopUnavailable, err)
		return
	}
	s := &wlSession{conn: conn, client: c, builder: newModelBuilder(), windows: make(map[uint64]*wlr.ForeignToplevelHandle), workspaceHandles: make(map[uint32]*ext.ExtWorkspaceHandle), wake: make(chan struct{}, 1)}
	defer func() { c.err = errors.Join(c.err, s.close()) }()
	setupCanceled := make(chan struct{})
	cancelSetup := context.AfterFunc(ctx, func() { _ = conn.Display().Close(); close(setupCanceled) })
	err = s.bind()
	for range 2 {
		if err != nil {
			break
		}
		err = conn.Roundtrip()
		if err == nil {
			err = s.sync()
		}
	}
	if !cancelSetup() {
		<-setupCanceled
	}
	if err = errors.Join(err, ctx.Err()); err != nil {
		ready <- fmt.Errorf("%w: initialize Wayland desktop: %w", domain.ErrDesktopUnavailable, err)
		return
	}
	ready <- nil
	for {
		select {
		case <-ctx.Done():
			return
		case <-c.stop:
			return
		case <-s.wake:
			err = s.sync()
		case <-conn.Wake():
			err = s.sync()
		case r := <-c.requests:
			// Apply received closes/removals before accessing a target.
			err = s.sync()
			switch {
			case err != nil:
				r.reply <- errors.Join(domain.ErrDesktopUnavailable, err)
			case r.ctx.Err() != nil:
				r.reply <- r.ctx.Err()
			case ctx.Err() != nil:
				r.reply <- ctx.Err()
			default:
				// A request blocked on a full socket ends with its context:
				// the connection is then closed and the desktop is lost.
				dead, applyErr := interruptible(r.ctx, conn.Display().Close, func() error { return r.apply(s) })
				r.reply <- applyErr
				if dead {
					err = applyErr
				}
			}
		}
		if err != nil {
			c.err = fmt.Errorf("%w: follow Wayland desktop: %w", domain.ErrDesktopUnavailable, err)
			log.Warn().Err(c.err).Msg("lost Wayland desktop")
			return
		}
	}
}

func (s *wlSession) close() error {
	// The managers have no destroy request. The connection releases the
	// remaining proxies; finished managers have already been destroyed.
	var err error
	if !s.conn.Display().Closed() {
		// The compositor may have stopped reading: bound the final requests.
		ctx, cancel := context.WithTimeout(context.Background(), shutdownTimeout)
		_, err = interruptible(ctx, s.conn.Display().Close, func() error {
			var err error
			if s.toplevels != nil && !s.toplevelFinished {
				err = errors.Join(err, s.toplevels.Stop())
			}
			if s.workspaces != nil && !s.workspaceFinished {
				err = errors.Join(err, s.workspaces.Stop())
			}
			return err
		})
		cancel()
	}
	return errors.Join(err, s.conn.Close())
}

// shutdownTimeout bounds the requests sent while closing a connection.
const shutdownTimeout = time.Second

func (s *wlSession) bind() error {
	var err error
	var version uint32
	s.toplevels, version, err = s.conn.Bind(wlr.ForeignToplevelManagerInterface, 3, func(ctx *wl.Context) *wlr.ForeignToplevelManager {
		m := wlr.NewForeignToplevelManager(ctx)
		m.OnFinished(func() { s.enqueue(func() { s.toplevelFinished = true }) })
		m.OnToplevel(s.onToplevel)
		return m
	})
	if errors.Is(err, neferclient.ErrGlobalNotFound) {
		return fmt.Errorf("%w: %w", errForeignToplevelUnavailable, err)
	}
	if err == nil && version < 3 {
		return fmt.Errorf("%w v3", errForeignToplevelUnavailable)
	}
	if err != nil {
		return fmt.Errorf("bind wlr-foreign-toplevel-management: %w", err)
	}
	s.workspaces, _, err = s.conn.Bind(ext.ExtWorkspaceManagerInterface, 1, func(ctx *wl.Context) *ext.ExtWorkspaceManager {
		m := ext.NewExtWorkspaceManager(ctx)
		m.OnWorkspaceGroup(s.onGroup)
		m.OnWorkspace(s.onWorkspace)
		m.OnDone(func() { s.enqueue(func() { s.builder.workspaceDone(); s.publish() }) })
		m.OnFinished(func() { s.enqueue(func() { s.workspaceFinished = true }) })
		return m
	})
	if err != nil && !errors.Is(err, neferclient.ErrGlobalNotFound) {
		return fmt.Errorf("bind ext-workspace: %w", err)
	}
	s.seat, _, err = s.conn.Bind(wayland.SeatInterface, 1, wayland.NewSeat)
	if err != nil {
		return fmt.Errorf("bind wl_seat: %w", err)
	}
	return nil
}

func (s *wlSession) onToplevel(h *wlr.ForeignToplevelHandle) {
	var p *pendingWindow // assigned and read only by queued owner callbacks
	s.enqueue(func() { p = s.builder.announceWindow(); s.windows[p.ID] = h })
	h.OnTitle(func(title string) { s.enqueue(func() { p.Title = title }) })
	h.OnAppId(func(app string) { s.enqueue(func() { p.AppID = app }) })
	h.OnState(func(raw []byte) {
		// Decode before returning: the array belongs to the event.
		var state pendingWindow
		state.state(raw)
		s.enqueue(func() { p.Activated, p.Fullscreen = state.Activated, state.Fullscreen })
	})
	h.OnOutputEnter(func(id uint32) { s.enqueue(func() { p.output(id, true) }) })
	h.OnOutputLeave(func(id uint32) { s.enqueue(func() { p.output(id, false) }) })
	h.OnDone(func() {
		s.enqueue(func() {
			s.builder.windowDone(p.ID, func(id uint32) string { return s.outputs[id].Name })
			s.publish()
		})
	})
	h.OnClosed(func() {
		s.enqueue(func() {
			s.builder.windowClosed(p.ID)
			s.publish()
			delete(s.windows, p.ID)
			s.cleanup = append(s.cleanup, h.Destroy)
		})
	})
}

func (s *wlSession) onGroup(h *ext.ExtWorkspaceGroupHandle) {
	id := h.ID()
	var g *workspaceGroup
	s.enqueue(func() { g = s.builder.announceGroup(id) })
	h.OnOutputEnter(func(id uint32) { s.enqueue(func() { g.output(id, true) }) })
	h.OnOutputLeave(func(id uint32) { s.enqueue(func() { g.output(id, false) }) })
	h.OnWorkspaceEnter(func(id uint32) { s.enqueue(func() { g.workspace(id, true) }) })
	h.OnWorkspaceLeave(func(id uint32) { s.enqueue(func() { g.workspace(id, false) }) })
	h.OnRemoved(func() {
		s.enqueue(func() {
			delete(s.builder.groups, id)
			s.cleanup = append(s.cleanup, h.Destroy)
		})
	})
}

func (s *wlSession) onWorkspace(h *ext.ExtWorkspaceHandle) {
	id := h.ID()
	var w *workspaceEntry
	s.enqueue(func() { w = s.builder.announceWorkspace(id); s.workspaceHandles[id] = h })
	h.OnName(func(name string) { s.enqueue(func() { w.Name = name }) })
	h.OnState(func(bits uint32) { s.enqueue(func() { w.state(bits) }) })
	h.OnRemoved(func() {
		s.enqueue(func() {
			s.builder.removeWorkspace(w)
			delete(s.workspaceHandles, id)
			s.cleanup = append(s.cleanup, h.Destroy)
		})
	})
}
