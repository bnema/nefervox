package desktop

import (
	"context"
	"fmt"
	"sync"
	"time"

	"bnema.dev/libnefer/control"

	"bnema.dev/nefervox/internal/domain"
)

// handSettle is how long after a hand gesture a focus change is taken as
// caused by it.
const handSettle = 300 * time.Millisecond

type desktopView interface {
	Snapshot() model
	Changed() <-chan struct{}
	Lost() <-chan struct{}
	Err() error
}

var _ desktopView = (*wlClient)(nil)

// InputStream supplies optional NeferWL input and lifecycle notifications.
type InputStream interface {
	Next(context.Context) (control.Event, error)
	Close() error
}

const resumeSettle = 500 * time.Millisecond

type watchGuard struct {
	view      desktopView
	src       InputStream
	cancel    context.CancelFunc
	done      <-chan struct{}
	lost      chan struct{}
	workers   sync.WaitGroup
	closeOnce sync.Once
	closeErr  error

	mu                            sync.Mutex
	err                           error
	closing                       bool
	focus                         focusState
	armed, inFlight, hand, paused bool
	quiet                         time.Time
	handSettleUntil               time.Time
	// tagged is set once the stream has reported virtual input: the server
	// then marks our own virtual devices, and plain input is physical.
	tagged bool
	// doubted is set when plain input was ignored as possibly ours before the
	// stream was known to tag virtual input.
	doubted bool
}

func startWatchGuard(view desktopView, src InputStream) *watchGuard {
	ctx, cancel := context.WithCancel(context.Background())
	g := &watchGuard{view: view, src: src, cancel: cancel, done: ctx.Done(), lost: make(chan struct{})}
	// Subscribe before reading the baseline so an intervening change wakes us.
	changed := view.Changed()
	g.focus = focusOf(view.Snapshot())
	g.workers.Go(func() { g.watchView(ctx, changed) })
	if src != nil {
		g.workers.Go(func() { g.watchInput(ctx) })
	}
	return g
}

func focusedID(m model) uint64 {
	w, _ := m.Focused()
	return w.ID
}

// focusState is the focused window and the owner's focus sequence. Equal
// IDs with different sequences mean focus left and came back.
type focusState struct{ id, seq uint64 }

func focusOf(m model) focusState { return focusState{focusedID(m), m.focusSeq} }

func (g *watchGuard) watchView(ctx context.Context, changed <-chan struct{}) {
	for {
		select {
		case <-ctx.Done():
			return
		case <-g.view.Lost():
			g.trip(sessionLoss("Wayland desktop", g.view.Err()))
			return
		case <-changed:
			changed = g.view.Changed()
			g.mu.Lock()
			g.checkFocusLocked(focusOf(g.view.Snapshot()))
			g.mu.Unlock()
		}
	}
}

func sessionLoss(source string, cause error) error {
	if cause == nil {
		return fmt.Errorf("%w: %s", domain.ErrSessionLost, source)
	}
	return fmt.Errorf("%w: %s: %w", domain.ErrSessionLost, source, cause)
}

func (g *watchGuard) watchInput(ctx context.Context) {
	for ctx.Err() == nil {
		ev, err := g.src.Next(ctx)
		if err != nil {
			g.trip(sessionLoss("desktop input stream", err))
			return
		}
		switch ev.Kind {
		case control.EventInput:
			g.mu.Lock()
			g.inputLocked(ev.Virtual)
			g.mu.Unlock()
		case control.EventLocked:
			g.trip(domain.ErrDesktopLocked)
			return
		case control.EventEnd, control.EventDisconnected:
			g.trip(sessionLoss("desktop input stream", ev.Err))
			return
		}
	}
}

// inputLocked applies one input event. Virtual input comes from our hands or
// another program's virtual device and never trips. Physical input trips
// whenever the guard is armed, outside a confirmation and its resume quiet
// period, even while the agent's own gesture runs.
//
// Servers without virtual tagging report our gestures as plain input. There
// is no capability flag, so until the stream has shown one virtual event,
// plain input during a hand gesture or its settle period is taken as ours.
// A tagging server can still send a physical line just before the first
// virtual one when both are pending; that doubted input then trips once the
// virtual line proves the server tags.
func (g *watchGuard) inputLocked(virtual bool) {
	if virtual {
		g.tagged = true
		if g.doubted {
			g.tripLocked(domain.ErrUserTakeover)
		}
		return
	}
	now := time.Now()
	if !g.armed || g.paused || now.Before(g.quiet) {
		return
	}
	if !g.tagged && (g.inFlight && g.hand || now.Before(g.handSettleUntil)) {
		g.doubted = true
		return
	}
	g.tripLocked(domain.ErrUserTakeover)
}

func (g *watchGuard) checkFocusLocked(current focusState) {
	if g.err != nil || g.closing {
		return
	}
	select {
	case <-g.view.Lost():
		g.tripLocked(sessionLoss("Wayland desktop", g.view.Err()))
	default:
		if !g.inFlight && current != g.focus {
			if time.Now().Before(g.handSettleUntil) {
				g.focus = current
			} else {
				g.tripLocked(domain.ErrFocusChanged)
			}
		}
	}
}

func (g *watchGuard) trip(err error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.tripLocked(err)
}

func (g *watchGuard) tripLocked(err error) {
	if g.closing || g.err != nil {
		return
	}
	g.err = err
	close(g.lost)
	g.cancel()
}

func (g *watchGuard) Lost() <-chan struct{} { return g.lost }
func (g *watchGuard) LossErr() error {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.err
}

func (g *watchGuard) check() error {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.checkFocusLocked(focusOf(g.view.Snapshot()))
	return g.err
}

func (g *watchGuard) begin(hand bool) error {
	g.mu.Lock()
	defer g.mu.Unlock()
	current := focusOf(g.view.Snapshot())
	g.checkFocusLocked(current)
	if g.err != nil {
		return g.err
	}
	if g.closing {
		return context.Canceled
	}
	if hand {
		g.focus = current
	}
	g.handSettleUntil = time.Time{}
	g.armed, g.inFlight, g.hand = true, true, hand
	return nil
}

// settle ends a window gesture that expects focus on the given window.
// Changes during the gesture are accepted if they end there; later ones trip.
func (g *watchGuard) settle(focus uint64) {
	g.mu.Lock()
	defer g.mu.Unlock()
	current := focusOf(g.view.Snapshot())
	g.inFlight, g.focus = false, focusState{focus, current.seq}
	g.handSettleUntil = time.Time{}
	g.checkFocusLocked(current)
}

func (g *watchGuard) settleHand() {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.inFlight = false
	g.focus = focusOf(g.view.Snapshot())
	g.handSettleUntil = time.Now().Add(handSettle)
}

func (g *watchGuard) waitFocus(ctx context.Context, id uint64, timeout time.Duration) error {
	timer := time.NewTimer(timeout)
	defer timer.Stop()
	timedOut := false
	for {
		changed := g.view.Changed()
		g.mu.Lock()
		snapshot := focusOf(g.view.Snapshot())
		g.checkFocusLocked(snapshot)
		current := snapshot.id
		err, closing := g.err, g.closing
		g.mu.Unlock()
		switch {
		case err != nil:
			return err
		case closing:
			return context.Canceled
		case ctx.Err() != nil:
			return ctx.Err()
		case current == id:
			return nil
		case timedOut:
			return fmt.Errorf("%w: waiting for focus on window %d: %w", domain.ErrActionUncertain, id, context.DeadlineExceeded)
		}
		select {
		case <-changed:
		case <-g.done:
		case <-ctx.Done():
		case <-timer.C:
			timedOut = true
		}
	}
}

func (g *watchGuard) pause() {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.paused = true
}

func (g *watchGuard) resume() {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.paused = false
	g.extendQuietLocked(resumeSettle)
}

func (g *watchGuard) extendQuietLocked(d time.Duration) {
	if until := time.Now().Add(d); until.After(g.quiet) {
		g.quiet = until
	}
}

func (g *watchGuard) close() error {
	g.closeOnce.Do(func() {
		g.mu.Lock()
		g.closing = true
		g.mu.Unlock()
		g.cancel()
		if g.src != nil {
			g.closeErr = g.src.Close()
		}
		g.workers.Wait()
	})
	return g.closeErr
}
