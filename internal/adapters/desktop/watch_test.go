package desktop

import (
	"context"
	"errors"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"bnema.dev/libnefer/control"
	desktopmocks "bnema.dev/nefervox/internal/mocks/desktop"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"

	"bnema.dev/nefervox/internal/domain"
)

func watchViewFrom(t *testing.T) (desktopView, func(uint64), func(), error) {
	t.Helper()
	view := newViewDouble(t)
	var mu sync.Mutex
	focus := uint64(1)
	changed, lost := make(chan struct{}), make(chan struct{})
	cause := errors.New("Wayland disconnected")
	view.EXPECT().Changed().RunAndReturn(func() <-chan struct{} {
		mu.Lock()
		defer mu.Unlock()
		return changed
	})
	view.EXPECT().Snapshot().RunAndReturn(func() model {
		mu.Lock()
		defer mu.Unlock()
		return model{Windows: []winInfo{{ID: focus, Activated: true}}}
	})
	view.EXPECT().Lost().Return(lost)
	view.EXPECT().Err().Return(cause).Maybe()
	return view, func(id uint64) {
		mu.Lock()
		defer mu.Unlock()
		focus = id
		close(changed)
		changed = make(chan struct{})
	}, func() { close(lost) }, cause
}

func requireWatchLoss(t *testing.T, g *watchGuard, want error) {
	t.Helper()
	synctest.Wait()
	if want == nil {
		require.NoError(t, g.LossErr())
		select {
		case <-g.Lost():
			t.Fatal("guard tripped")
		default:
		}
	} else {
		select {
		case <-g.Lost():
		default:
			t.Fatal("guard did not trip")
		}
		require.ErrorIs(t, g.LossErr(), want)
		require.ErrorIs(t, g.check(), want)
		require.ErrorIs(t, g.begin(false), want)
	}
}

func TestWatchFocus(t *testing.T) {
	for _, tt := range []struct {
		name    string
		gesture bool
		hand    bool
		settle  uint64
		want    error
	}{
		{name: "unexpected change", want: domain.ErrFocusChanged},
		{name: "window gesture", gesture: true, settle: 2},
		{name: "wrong focus at settle", gesture: true, settle: 3, want: domain.ErrFocusChanged},
		{name: "hand gesture", gesture: true, hand: true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				view, setFocus, _, _ := watchViewFrom(t)
				g := startWatchGuard(view, nil)
				defer func() { require.NoError(t, g.close()) }()
				if tt.gesture {
					require.NoError(t, g.begin(tt.hand))
				}
				setFocus(2)
				if tt.gesture {
					requireWatchLoss(t, g, nil)
					if tt.hand {
						g.settleHand()
					} else {
						g.settle(tt.settle)
					}
				}
				requireWatchLoss(t, g, tt.want)
				if tt.want == nil {
					if tt.hand {
						<-time.After(handSettle)
					}
					setFocus(1)
					requireWatchLoss(t, g, domain.ErrFocusChanged)
				}
			})
		})
	}
}

func TestWatchInput(t *testing.T) {
	virtual := control.Event{Kind: control.EventInput, Virtual: true}
	physical := control.Event{Kind: control.EventInput}
	window := func(t *testing.T, g *watchGuard) { require.NoError(t, g.begin(false)) }
	handInFlight := func(t *testing.T, g *watchGuard) { require.NoError(t, g.begin(true)) }
	handSettled := func(t *testing.T, g *watchGuard) { require.NoError(t, g.begin(true)); g.settleHand() }
	for _, tt := range []struct {
		name    string
		tagged  bool // the server has sent a virtual event before
		prepare func(*testing.T, *watchGuard)
		event   control.Event
		quiet   time.Duration // input before this trips nothing; after, it trips
		trips   bool
	}{
		{name: "before first gesture", event: physical},
		{name: "window gesture", prepare: window, event: physical, trips: true},
		{name: "paused", prepare: func(t *testing.T, g *watchGuard) { window(t, g); g.pause() }, event: physical},
		{name: "resume quiet", prepare: func(t *testing.T, g *watchGuard) { window(t, g); g.pause(); g.resume() }, event: physical, quiet: resumeSettle},
		{name: "virtual never trips", tagged: true, prepare: window, event: virtual},
		{name: "virtual during hand", tagged: true, prepare: handInFlight, event: virtual},
		{name: "physical during hand", tagged: true, prepare: handInFlight, event: physical, trips: true},
		{name: "physical during hand settle", tagged: true, prepare: handSettled, event: physical, trips: true},
		{name: "legacy server during hand", prepare: handInFlight, event: physical},
		{name: "legacy server after hand settles", prepare: handSettled, event: physical, quiet: handSettle},
		{name: "legacy server window gesture", prepare: window, event: physical, trips: true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				view, _, _, _ := watchViewFrom(t)
				f := newFeed()
				g := startWatchGuard(view, streamFrom(t, f))
				defer func() { require.NoError(t, g.close()) }()
				if tt.tagged {
					f.events <- virtual
				}
				if tt.prepare != nil {
					tt.prepare(t, g)
				}
				if tt.quiet != 0 {
					<-time.After(tt.quiet - time.Millisecond)
				}
				f.events <- tt.event
				if tt.trips {
					requireWatchLoss(t, g, domain.ErrUserTakeover)
					return
				}
				requireWatchLoss(t, g, nil)
				if tt.quiet != 0 {
					<-time.After(time.Millisecond)
					f.events <- tt.event
					requireWatchLoss(t, g, domain.ErrUserTakeover)
				}
			})
		})
	}
}

func TestWatchLifecycle(t *testing.T) {
	for _, tt := range []struct {
		name                           string
		kind                           control.EventKind
		readError, viewLost, nilStream bool
		want                           error
	}{
		{name: "locked while paused", kind: control.EventLocked, want: domain.ErrDesktopLocked},
		{name: "end", kind: control.EventEnd, want: domain.ErrSessionLost},
		{name: "disconnected", kind: control.EventDisconnected, want: domain.ErrSessionLost},
		{name: "read error", readError: true, want: domain.ErrSessionLost},
		{name: "view lost", viewLost: true, nilStream: true, want: domain.ErrSessionLost},
		{name: "close with stream"},
		{name: "close without stream", nilStream: true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				view, _, loseView, viewCause := watchViewFrom(t)
				f := newFeed()
				var src InputStream
				if !tt.nilStream {
					src = streamFrom(t, f)
				}
				g := startWatchGuard(view, src)
				defer func() { require.NoError(t, g.close()) }()
				g.pause()
				cause := errors.New("stream closed")
				if !tt.nilStream {
					// These describe a different state source; neither can change focus.
					f.events <- stateEvent(control.EventState, 2, 99)
					f.events <- stateEvent(control.EventReset, 3, 99)
					requireWatchLoss(t, g, nil)
				}
				switch {
				case tt.viewLost:
					cause = viewCause
					loseView()
				case tt.readError:
					f.errs <- cause
				case tt.want != nil:
					f.events <- control.Event{Kind: tt.kind, Err: cause}
				default:
					require.NoError(t, g.close())
				}
				requireWatchLoss(t, g, tt.want)
				if tt.want == domain.ErrSessionLost {
					require.ErrorIs(t, g.LossErr(), cause)
				}
			})
		})
	}
}

func TestWatchWaitFocus(t *testing.T) {
	for _, tt := range []struct {
		name   string
		update bool
		trip   bool
		want   error
	}{
		{name: "success", update: true},
		{name: "timeout", want: domain.ErrActionUncertain},
		{name: "trip", trip: true, want: domain.ErrSessionLost},
	} {
		t.Run(tt.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				view, setFocus, loseView, _ := watchViewFrom(t)
				g := startWatchGuard(view, nil)
				defer func() { require.NoError(t, g.close()) }()
				require.NoError(t, g.begin(false))
				done := make(chan error, 1)
				go func() { done <- g.waitFocus(t.Context(), 2, time.Second) }()
				synctest.Wait()
				select {
				case <-done:
					t.Fatal("waitFocus returned before focus changed")
				default:
				}
				if tt.update {
					setFocus(2)
				}
				if tt.trip {
					loseView()
				}
				require.ErrorIs(t, <-done, tt.want)
			})
		})
	}
}

// feed drives a guard through a generated InputStream mock.
type feed struct {
	events chan control.Event
	errs   chan error
}

func newFeed() feed { return feed{events: make(chan control.Event), errs: make(chan error)} }

// streamFrom returns a InputStream mock that delivers what f sends and
// blocks until its context ends otherwise. A zero feed never delivers. It
// expects exactly one Close.
func streamFrom(t *testing.T, f feed) *desktopmocks.MockInputStream {
	t.Helper()
	src := desktopmocks.NewMockInputStream(t)
	src.EXPECT().Next(mock.Anything).RunAndReturn(func(ctx context.Context) (control.Event, error) {
		select {
		case ev := <-f.events:
			return ev, nil
		case err := <-f.errs:
			return control.Event{}, err
		case <-ctx.Done():
			return control.Event{}, ctx.Err()
		}
	})
	src.EXPECT().Close().Return(nil).Once()
	return src
}

func stateEvent(kind control.EventKind, rev, focus uint64) control.Event {
	ev := control.Event{Kind: kind, Rev: rev}
	if focus != 0 {
		ev.State.Window = &control.Window{ID: focus}
	}
	return ev
}

func TestHandFocusSettleWindow(t *testing.T) {
	for _, tt := range []struct {
		name          string
		delay         time.Duration
		windowGesture bool
		want          error
	}{
		{name: "late focus from hand accepted", delay: 100 * time.Millisecond},
		{name: "after hand grace", delay: 400 * time.Millisecond, want: domain.ErrFocusChanged},
		{name: "window settle remains strict", delay: 100 * time.Millisecond, windowGesture: true, want: domain.ErrFocusChanged},
	} {
		t.Run(tt.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				view, setFocus, _, _ := watchViewFrom(t)
				g := startWatchGuard(view, nil)
				defer func() { require.NoError(t, g.close()) }()
				require.NoError(t, g.begin(true))
				g.settleHand()
				if tt.windowGesture {
					require.NoError(t, g.begin(false))
					g.settle(1)
				}
				<-time.After(tt.delay)
				setFocus(2)
				requireWatchLoss(t, g, tt.want)
				if tt.want == nil {
					<-time.After(300 * time.Millisecond)
					require.NoError(t, g.check(), "late focus became the expected baseline")
					setFocus(1)
					requireWatchLoss(t, g, domain.ErrFocusChanged)
				}
			})
		})
	}
}

func TestAwaitInputReady(t *testing.T) {
	ended := errors.New("session ended")
	for _, tt := range []struct {
		name   string
		events []control.Event
		err    error
		cancel bool
		want   error
	}{
		{name: "reset", events: []control.Event{{Kind: control.EventReset}}},
		{name: "input before reset", events: []control.Event{{Kind: control.EventInput}, {Kind: control.EventReset}}},
		{name: "locked", events: []control.Event{{Kind: control.EventLocked}}, want: domain.ErrDesktopLocked},
		{name: "end", events: []control.Event{{Kind: control.EventEnd, Err: ended}}, want: domain.ErrSessionLost},
		{name: "disconnected", events: []control.Event{{Kind: control.EventDisconnected}}, want: domain.ErrSessionLost},
		{name: "error", err: ended, want: domain.ErrSessionLost},
		{name: "silent", want: context.DeadlineExceeded},
		{name: "cancelled", cancel: true, want: context.Canceled},
	} {
		t.Run(tt.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				f := newFeed()
				src := desktopmocks.NewMockInputStream(t)
				src.EXPECT().Next(mock.Anything).RunAndReturn(func(ctx context.Context) (control.Event, error) {
					select {
					case ev := <-f.events:
						return ev, nil
					case err := <-f.errs:
						return control.Event{}, err
					case <-ctx.Done():
						return control.Event{}, ctx.Err()
					}
				})
				ctx, cancel := context.WithCancel(t.Context())
				defer cancel()
				go func() {
					for _, ev := range tt.events {
						f.events <- ev
					}
					if tt.err != nil {
						f.errs <- tt.err
					}
					if tt.cancel {
						cancel()
					}
				}()
				start := time.Now()
				err := awaitInputReady(ctx, src)
				if tt.want == nil {
					require.NoError(t, err)
					return
				}
				require.ErrorIs(t, err, tt.want)
				if tt.name == "silent" {
					require.ErrorIs(t, err, domain.ErrSessionLost)
					require.Equal(t, inputReadyTimeout, time.Since(start))
				}
				if tt.name == "end" {
					require.ErrorIs(t, err, ended)
				}
			})
		})
	}
}

// Focus A→B→A between two reads of the guard leaves the same focused
// window in the snapshot; the owner's focus sequence still reveals it.
func TestWatchCoalescedFocus(t *testing.T) {
	focused := func(id uint64) model {
		return model{Windows: []winInfo{{ID: 1, Activated: id == 1}, {ID: 2, Activated: id == 2}}}
	}
	for _, tt := range []struct {
		name    string
		gesture bool
		want    error
	}{
		{name: "idle", want: domain.ErrFocusChanged},
		{name: "after window gesture", gesture: true, want: domain.ErrFocusChanged},
	} {
		t.Run(tt.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				c := &wlClient{changed: make(chan struct{}), lost: make(chan struct{})}
				c.publish(focused(1))
				g := startWatchGuard(c, nil)
				defer func() { require.NoError(t, g.close()) }()
				if tt.gesture {
					require.NoError(t, g.begin(false))
					g.settle(1)
				}
				// Hold the guard so it cannot read between the changes.
				g.mu.Lock()
				c.publish(focused(2))
				c.publish(focused(1))
				require.Equal(t, uint64(1), focusedID(c.Snapshot()))
				g.mu.Unlock()
				requireWatchLoss(t, g, tt.want)
			})
		})
	}
	t.Run("sequence", func(t *testing.T) {
		c := &wlClient{changed: make(chan struct{}), lost: make(chan struct{})}
		c.publish(focused(1))
		c.publish(focused(1))
		require.Equal(t, uint64(1), c.Snapshot().focusSeq)
		c.publish(focused(2))
		c.publish(focused(0))
		c.publish(focused(1))
		require.Equal(t, uint64(4), c.Snapshot().focusSeq)
	})
	t.Run("gesture accepts its own changes", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			c := &wlClient{changed: make(chan struct{}), lost: make(chan struct{})}
			c.publish(focused(1))
			g := startWatchGuard(c, nil)
			defer func() { require.NoError(t, g.close()) }()
			require.NoError(t, g.begin(false))
			c.publish(focused(0))
			c.publish(focused(2))
			synctest.Wait()
			g.settle(2)
			requireWatchLoss(t, g, nil)
		})
	})
}

// A tagging server may send pending physical input before the first virtual
// line: the doubted input trips once that line arrives. An old server never
// sends one.
func TestWatchDoubtedInput(t *testing.T) {
	for _, tt := range []struct {
		name   string
		tagged bool
	}{{"tagging server", true}, {"old server", false}} {
		t.Run(tt.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				view, _, _, _ := watchViewFrom(t)
				f := newFeed()
				g := startWatchGuard(view, streamFrom(t, f))
				defer func() { require.NoError(t, g.close()) }()
				require.NoError(t, g.begin(true))
				f.events <- control.Event{Kind: control.EventInput}
				requireWatchLoss(t, g, nil)
				if !tt.tagged {
					g.settleHand()
					<-time.After(handSettle)
					requireWatchLoss(t, g, nil)
					return
				}
				f.events <- control.Event{Kind: control.EventInput, Virtual: true}
				requireWatchLoss(t, g, domain.ErrUserTakeover)
			})
		})
	}
}
