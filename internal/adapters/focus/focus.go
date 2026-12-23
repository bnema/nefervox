// Package focus observes the focused toplevel on its own Wayland connection.
package focus

import (
	"context"
	"errors"
	"fmt"
	"sync"

	wlr "bnema.dev/go-wayland-bindings/client/wlrforeigntoplevelmanagement"
	"bnema.dev/libnefer/wayland"
	"bnema.dev/wlturbo/wl"

	"bnema.dev/nefervox/internal/ports"
)

// Watcher implements ports.FocusWatcher.
type Watcher struct{}

var _ ports.FocusWatcher = Watcher{}
var _ ports.FocusWatch = (*watch)(nil)

type watch struct {
	tracker *tracker
	stop    chan struct{}
	done    chan struct{}
	once    sync.Once
	err     error // published by closing done
}

func (w *watch) Changed() <-chan struct{} { return w.tracker.changed }
func (w *watch) Close() error {
	w.once.Do(func() { close(w.stop) })
	<-w.done
	return w.err
}

// Watch establishes the baseline after two protocol roundtrips.
func (Watcher) Watch(ctx context.Context) (ports.FocusWatch, error) {
	w := &watch{tracker: newTracker(), stop: make(chan struct{}), done: make(chan struct{})}
	ready := make(chan error, 1)
	go w.run(ctx, ready)
	if err := <-ready; err != nil {
		<-w.done // setup failures also finish cleanup before returning
		return nil, err
	}
	return w, nil
}

// run owns all connection operations. Protocol callbacks update the tracker
// and queue destructor requests for the owner.
func (w *watch) run(ctx context.Context, ready chan<- error) {
	defer close(w.done)
	conn, err := wayland.Connect(ctx, "")
	if err != nil {
		ready <- fmt.Errorf("connect: %w", err)
		return
	}
	defer func() { w.err = errors.Join(w.err, conn.Close()) }()
	// Like libnefer/wayland's setup, interrupt blocking roundtrips on cancellation.
	setupCanceled := make(chan struct{})
	cancelSetup := context.AfterFunc(ctx, func() {
		_ = conn.Display().Close()
		close(setupCanceled)
	})
	cleanup := newCleanupQueue()
	finished := false
	var next uint64
	mgr, _, err := conn.Bind(wlr.ForeignToplevelManagerInterface, 3, func(c *wl.Context) *wlr.ForeignToplevelManager {
		m := wlr.NewForeignToplevelManager(c)
		// The compositor stops sending events: observation is lost.
		m.OnFinished(func() { finished = true })
		m.OnToplevel(func(h *wlr.ForeignToplevelHandle) {
			next++
			id := next
			h.OnState(func(state []byte) { w.tracker.state(id, state) })
			h.OnDone(func() { w.tracker.done(id) })
			h.OnClosed(func() {
				w.tracker.closed(id)
				cleanup.add(h.Destroy)
			})
		})
		return m
	})
	if err == nil {
		err = conn.Roundtrip()
	}
	if err == nil {
		err = conn.Roundtrip()
	}
	if !cancelSetup() {
		<-setupCanceled
		err = errors.Join(err, ctx.Err())
	}
	if err != nil {
		ready <- fmt.Errorf("watch foreign toplevels: %w", err)
		return
	}
	defer func() {
		// This protocol has no manager destroy request. Stop plus local unregister
		// releases it; connection teardown releases the remaining handle proxies.
		if !finished {
			w.err = errors.Join(w.err, mgr.Stop())
		}
		conn.Context().Unregister(mgr)
	}()
	if err := cleanup.drain(); err != nil {
		ready <- fmt.Errorf("destroy closed toplevels: %w", err)
		return
	}
	if finished {
		ready <- errors.New("watch foreign toplevels: manager finished")
		return
	}
	w.tracker.start()
	ready <- nil
	for {
		var err error
		select {
		case <-ctx.Done():
			return
		case <-w.stop:
			return
		case <-cleanup.wake:
			err = cleanup.drain()
		case <-conn.Wake():
			err = conn.Dispatch(nil)
			if err == nil && finished {
				err = errors.New("foreign toplevel manager finished")
			}
		}
		if err != nil {
			// Losing observation must not allow typing to continue unchecked.
			w.tracker.mu.Lock()
			w.tracker.signal()
			w.tracker.mu.Unlock()
			w.err = err
			return
		}
	}
}
