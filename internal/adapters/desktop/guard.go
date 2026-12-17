package desktop

import (
	"context"
	"fmt"
	"sync"
	"time"

	"bnema.dev/libnefer/control"

	"bnema.dev/nefervox/internal/domain"
)

// resumeSettle is how long input stays ignored after a confirmation: it
// covers the release of the confirming key and an input line the server
// coalesced (up to 100 ms) and delivered late.
const resumeSettle = 500 * time.Millisecond

// StateStream is the desktop state subscription the guard reads.
// *control.Subscription implements it.
type StateStream interface {
	Next(ctx context.Context) (control.Event, error)
	Close() error
}

// guard follows the desktop while a command runs and trips on the first of:
// the desktop locks, the session is lost, the user gives input after the
// first gesture, or the focus changes to a window our last gesture did not
// focus. Lost closes once with that error.
type guard struct {
	src    StateStream
	cancel context.CancelFunc
	done   chan struct{}
	lost   chan struct{}

	mu       sync.Mutex
	err      error // the trip cause, set when lost closes
	closing  bool
	state    control.State
	rev      uint64
	changed  chan struct{} // closed and replaced on every update
	armed    bool          // a gesture started: input means takeover
	inFlight bool          // a gesture is running: its own state changes are expected
	paused   bool
	quiet    time.Time // input is ignored until then
	// focus is the window expected to have focus in every state above
	// focusRev: the focus at Open, then the focus of our last reply.
	focus    uint64
	focusRev uint64
}

// startGuard follows src from its first reset first and starts reading.
func startGuard(src StateStream, first control.Event) *guard {
	ctx, cancel := context.WithCancel(context.Background())
	g := &guard{
		src: src, cancel: cancel, done: make(chan struct{}), lost: make(chan struct{}),
		state: first.State, rev: first.Rev, changed: make(chan struct{}),
		focus: first.State.FocusedID(), focusRev: first.Rev,
	}
	go g.run(ctx)
	return g
}

func (g *guard) run(ctx context.Context) {
	defer close(g.done)
	for {
		ev, err := g.src.Next(ctx)
		if err != nil {
			if ctx.Err() == nil {
				g.trip(fmt.Errorf("%w: desktop state stream: %w", domain.ErrSessionLost, err))
			}
			return
		}
		switch ev.Kind {
		case control.EventReset, control.EventState:
			g.observe(ev)
		case control.EventInput:
			g.input()
		case control.EventLocked:
			g.trip(domain.ErrDesktopLocked)
			return
		case control.EventEnd, control.EventDisconnected:
			g.trip(fmt.Errorf("%w: desktop state stream: %w", domain.ErrSessionLost, ev.Err))
			return
		}
	}
}

func (g *guard) observe(ev control.Event) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.state, g.rev = ev.State, ev.Rev
	g.broadcast()
	if !g.inFlight && ev.Rev > g.focusRev && ev.State.FocusedID() != g.focus {
		g.tripLocked(domain.ErrFocusChanged)
	}
}

func (g *guard) input() {
	g.mu.Lock()
	defer g.mu.Unlock()
	if !g.armed || g.paused || time.Now().Before(g.quiet) {
		return
	}
	g.tripLocked(domain.ErrUserTakeover)
}

func (g *guard) trip(err error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.tripLocked(err)
}

func (g *guard) tripLocked(err error) {
	if g.err != nil || g.closing {
		return
	}
	g.err = err
	close(g.lost)
	g.broadcast()
}

func (g *guard) broadcast() {
	close(g.changed)
	g.changed = make(chan struct{})
}

// check returns the trip error, if any.
func (g *guard) check() error {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.err
}

// begin checks the guard before a gesture and arms it: from now on user
// input stops the command. The gesture's own state changes are not checked
// until settle.
func (g *guard) begin() error {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.err != nil {
		return g.err
	}
	g.armed, g.inFlight = true, true
	return nil
}

// settle ends a gesture whose reply carried rev and the focused window
// focus: later states must keep that focus. rev 0 (no reply state) keeps the
// previous expectation.
func (g *guard) settle(rev, focus uint64) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.inFlight = false
	if rev == 0 {
		return
	}
	if rev > g.focusRev {
		g.focusRev = rev
	}
	g.focus = focus
	if g.rev > rev && g.state.FocusedID() != focus {
		g.tripLocked(domain.ErrFocusChanged)
	}
}

// waitRev waits until the guard has seen a state at rev or later.
func (g *guard) waitRev(ctx context.Context, rev uint64) error {
	for {
		g.mu.Lock()
		err, seen, ch := g.err, g.rev >= rev, g.changed
		g.mu.Unlock()
		switch {
		case err != nil:
			return err
		case seen:
			return nil
		}
		select {
		case <-ch:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
}

// current returns the last state seen and its revision; the state is
// read-only.
func (g *guard) current() (control.State, uint64) {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.state, g.rev
}

// pause ignores input until resume: the user answers a confirmation.
func (g *guard) pause() {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.paused = true
}

// resume ends a pause; input stays ignored for resumeSettle. Lock, focus
// and session checks never pause.
func (g *guard) resume() {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.paused = false
	g.quiet = time.Now().Add(resumeSettle)
}

// lossErr returns the trip error once lost is closed.
func (g *guard) lossErr() error { return g.check() }

// close stops the guard and its stream without tripping it.
func (g *guard) close() error {
	g.mu.Lock()
	g.closing = true
	g.mu.Unlock()
	g.cancel()
	err := g.src.Close()
	<-g.done
	return err
}
