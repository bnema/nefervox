package desktop

import (
	"context"
	"fmt"
	"sync"
	"time"

	"bnema.dev/libnefer/control"
	"bnema.dev/zerowrap"

	"bnema.dev/nefervox/internal/domain"
)

// handSettle is the grace after a hand gesture: delayed input from any hand
// gesture is not taken as the user's, and a focus change after a pointer
// gesture is taken as caused by it. Keyboard gestures get no focus grace.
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
	log       zerowrap.Logger
	view      desktopView
	src       InputStream
	cancel    context.CancelFunc
	done      <-chan struct{}
	lost      chan struct{}
	workers   sync.WaitGroup
	closeOnce sync.Once
	closeErr  error

	mu                                 sync.Mutex
	err                                error
	closing                            bool
	focus                              focusState
	armed, inFlight, hand, paused      bool
	quiet                              time.Time
	inputSettleUntil, focusSettleUntil time.Time
	keyboard                           bool
	lookFocus                          focusState
	gestureFocus                       func(model) bool
	// tagged means the server marks virtual input, so plain input is physical.
	tagged bool
}

func startWatchGuard(view desktopView, src InputStream, tagged bool, log zerowrap.Logger) *watchGuard {
	ctx, cancel := context.WithCancel(context.Background())
	g := &watchGuard{log: log, view: view, src: src, tagged: tagged, cancel: cancel, done: ctx.Done(), lost: make(chan struct{})}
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
			g.checkModelLocked(g.view.Snapshot())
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

// inputLocked applies one input event. Input never trips before the first
// gesture, during a confirmation, or in the quiet period after one.
//
// A server that tags virtual input (its hello advertises it) reports our
// hands and other programs' virtual devices as virtual: those never trip, and
// plain input is the user's and trips at any time, even during our gestures.
// An older server reports our gestures as plain input, so plain input is
// ignored during a hand gesture and its settle period.
func (g *watchGuard) inputLocked(virtual bool) {
	now := time.Now()
	switch {
	case !g.armed || g.paused || now.Before(g.quiet):
	case g.tagged && virtual:
	case !g.tagged && (g.inFlight && g.hand || now.Before(g.inputSettleUntil)):
	default:
		g.tripLocked(domain.ErrUserTakeover, focusedID(g.view.Snapshot()))
	}
}

func (g *watchGuard) checkModelLocked(m model) {
	g.checkFocusLocked(focusOf(m))
	if g.gestureFocus != nil && !g.gestureFocus(m) {
		g.tripLocked(domain.ErrFocusChanged, focusedID(m))
	}
}

func (g *watchGuard) checkFocusLocked(current focusState) {
	if g.err != nil || g.closing {
		return
	}
	select {
	case <-g.view.Lost():
		g.tripLocked(sessionLoss("Wayland desktop", g.view.Err()), current.id)
	default:
		switch {
		case current == g.focus:
		case !g.keyboard && (g.inFlight && g.hand || time.Now().Before(g.focusSettleUntil)):
			// Foreign toplevels do not expose hit-test geometry. Follow the
			// observed focus, including bounces; tagged physical input still trips.
			g.focus = current
		case !g.inFlight || g.keyboard:
			g.tripLocked(domain.ErrFocusChanged, current.id)
		}
	}
}

func (g *watchGuard) trip(err error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.tripLocked(err, focusedID(g.view.Snapshot()))
}

func (g *watchGuard) tripLocked(err error, currentID uint64) {
	if g.closing || g.err != nil {
		return
	}
	g.log.Info().Str("reason", domain.KnownErrorClass(err)).Uint64("focus_before", g.focus.id).
		Uint64("focus_after", currentID).Msg("desktop guard tripped")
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
	_, err := g.checkedSnapshot()
	return err
}

func (g *watchGuard) checkedSnapshot() (model, error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	m := g.view.Snapshot()
	g.checkModelLocked(m)
	return m, g.err
}

func (g *watchGuard) begin(hand bool) error { return g.beginGesture(hand, false) }

func (g *watchGuard) beginGesture(hand, keyboard bool) error {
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
	if keyboard && (current.id == 0 || current != g.lookFocus) {
		return domain.ErrKeyboardTargetUnverified
	}
	g.keyboard = keyboard
	g.focusSettleUntil = time.Time{}
	g.armed, g.inFlight, g.hand = true, true, hand
	return nil
}

func (g *watchGuard) restrictGestureFocus(allowed func(model) bool) error {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.gestureFocus = allowed
	g.checkModelLocked(g.view.Snapshot())
	return g.err
}

// settle ends a window gesture that expects focus on the given window.
// Changes during the gesture are accepted if they end there; later ones trip.
func (g *watchGuard) settle(focus uint64) {
	g.mu.Lock()
	defer g.mu.Unlock()
	m := g.view.Snapshot()
	// Still in flight: only the gesture's restriction can trip here.
	g.checkModelLocked(m)
	current := focusOf(m)
	g.gestureFocus = nil
	g.inFlight, g.focus = false, focusState{focus, current.seq}
	g.focusSettleUntil = time.Time{}
	g.checkFocusLocked(current)
}

func (g *watchGuard) settleHand() {
	g.mu.Lock()
	defer g.mu.Unlock()
	current := focusOf(g.view.Snapshot())
	g.checkFocusLocked(current)
	g.inFlight = false
	g.inputSettleUntil = time.Now().Add(handSettle)
	if !g.keyboard {
		g.focusSettleUntil = g.inputSettleUntil
	}
	g.keyboard = false
}

func (g *watchGuard) recordLook(before focusState) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.lookFocus = focusState{}
	if before == focusOf(g.view.Snapshot()) {
		g.lookFocus = before
	}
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
