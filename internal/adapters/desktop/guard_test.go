package desktop

import (
	"context"
	"testing"
	"testing/synctest"
	"time"

	"bnema.dev/libnefer/control"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"

	"bnema.dev/nefervox/internal/domain"
	desktopmocks "bnema.dev/nefervox/internal/mocks/desktop"
)

// openGuarded opens an executor over a stream fixture and returns its guard.
func openGuarded(t *testing.T, stream string) (*executor, *guard) {
	t.Helper()
	srv := newServer(t, fullCaps, []string{"state", "locked", "end", "input"}, stream)
	x, err := executors(srv).Open(context.Background(), false)
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, x.Close()) })
	ex := x.(*executor)
	return ex, ex.guard
}

func TestGuardStream(t *testing.T) {
	for _, tc := range []struct {
		stream string
		want   error
	}{
		{"guard_locked.jsonl", domain.ErrDesktopLocked},
		{"guard_dropped.jsonl", domain.ErrSessionLost},
		{"guard_end.jsonl", domain.ErrSessionLost},
		{"guard_focus.jsonl", domain.ErrFocusChanged},
	} {
		t.Run(tc.stream, func(t *testing.T) {
			x, g := openGuarded(t, tc.stream)
			<-x.Lost()
			require.ErrorIs(t, x.LossErr(), tc.want)
			require.ErrorIs(t, g.begin(), tc.want, "no gesture after a trip")
		})
	}
}

func TestGuardInputBeforeFirstGestureIsIgnored(t *testing.T) {
	x, g := openGuarded(t, "guard_input.jsonl")
	// The input line comes before rev 2: once rev 2 is seen, it was handled.
	require.NoError(t, g.waitRev(t.Context(), 2))
	require.NoError(t, x.LossErr())
	select {
	case <-x.Lost():
		t.Fatal("input before the first gesture tripped the guard")
	default:
	}
}

// feed drives a guard through a generated StateStream mock.
type feed struct {
	events chan control.Event
	errs   chan error
}

func newFeed() feed { return feed{events: make(chan control.Event), errs: make(chan error)} }

// streamFrom returns a StateStream mock that delivers what f sends and
// blocks until its context ends otherwise. A zero feed never delivers. It
// expects exactly one Close.
func streamFrom(t *testing.T, f feed) *desktopmocks.MockStateStream {
	t.Helper()
	src := desktopmocks.NewMockStateStream(t)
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

func startFake(t *testing.T, focus uint64) (*guard, feed) {
	t.Helper()
	f := newFeed()
	src := streamFrom(t, f)
	g := startGuard(src, stateEvent(control.EventReset, 1, focus))
	t.Cleanup(func() { require.NoError(t, g.close()) })
	return g, f
}

func stateEvent(kind control.EventKind, rev, focus uint64) control.Event {
	ev := control.Event{Kind: kind, Rev: rev}
	if focus != 0 {
		ev.State.Window = &control.Window{ID: focus}
	}
	return ev
}

func (f feed) send(ev control.Event) {
	f.events <- ev
	synctest.Wait()
}

func tripped(g *guard) bool {
	select {
	case <-g.lost:
		return true
	default:
		return false
	}
}

func TestGuardTakeoverAfterFirstGesture(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		g, f := startFake(t, 10)
		f.send(control.Event{Kind: control.EventInput})
		require.False(t, tripped(g), "not armed yet")

		require.NoError(t, g.begin())
		g.settle(2, 10)
		f.send(control.Event{Kind: control.EventInput})
		require.True(t, tripped(g))
		require.ErrorIs(t, g.lossErr(), domain.ErrUserTakeover)

		// Lost closes once; the first cause stays.
		f.send(control.Event{Kind: control.EventLocked})
		require.ErrorIs(t, g.lossErr(), domain.ErrUserTakeover)
	})
}

func TestGuardOwnFocusChange(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		g, f := startFake(t, 10)
		require.NoError(t, g.begin())
		// Our gesture focuses 11: its state lines arrive before the reply.
		f.send(stateEvent(control.EventState, 2, 11))
		g.settle(2, 11)
		require.NoError(t, g.waitRev(t.Context(), 2))
		f.send(stateEvent(control.EventState, 3, 11))
		require.False(t, tripped(g))

		// The reply can also arrive before its state line.
		require.NoError(t, g.begin())
		g.settle(4, 10)
		f.send(stateEvent(control.EventState, 4, 10))
		require.False(t, tripped(g))

		// Then something else moves the focus.
		f.send(stateEvent(control.EventState, 5, 11))
		require.ErrorIs(t, g.lossErr(), domain.ErrFocusChanged)
	})
}

func TestGuardFocusChangedBeforeReplySettles(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		g, f := startFake(t, 10)
		require.NoError(t, g.begin())
		f.send(stateEvent(control.EventState, 2, 11)) // our gesture
		f.send(stateEvent(control.EventState, 3, 12)) // not ours, before settle
		require.False(t, tripped(g), "states are not checked while a gesture runs")
		g.settle(2, 11)
		require.ErrorIs(t, g.lossErr(), domain.ErrFocusChanged)
	})
}

func TestGuardStreamError(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		g, f := startFake(t, 10)
		f.errs <- control.ErrClosed
		synctest.Wait()
		require.ErrorIs(t, g.lossErr(), domain.ErrSessionLost)
		require.ErrorIs(t, g.waitRev(t.Context(), 9), domain.ErrSessionLost)
	})
}

func TestGuardWaitRev(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		g, f := startFake(t, 10)
		done := make(chan error, 1)
		go func() { done <- g.waitRev(t.Context(), 3) }()
		f.send(stateEvent(control.EventState, 2, 10))
		require.Empty(t, done)
		f.send(stateEvent(control.EventState, 3, 10))
		require.NoError(t, <-done)
		st, rev := g.current()
		require.Equal(t, uint64(3), rev)
		require.Equal(t, uint64(10), st.FocusedID())

		ctx, cancel := context.WithCancel(t.Context())
		cancel()
		require.ErrorIs(t, g.waitRev(ctx, 9), context.Canceled)
	})
}

// A confirmation: the user presses the command key while the prompt shows,
// releases it right after, and the server may deliver that input late.
func TestGuardConfirmation(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		g, f := startFake(t, 10)
		require.NoError(t, g.begin())
		g.settle(2, 10)

		g.pause()
		f.send(control.Event{Kind: control.EventInput})
		time.Sleep(10 * time.Second) // the prompt stays up
		f.send(control.Event{Kind: control.EventInput})
		require.False(t, tripped(g), "input during the prompt")

		g.resume()
		time.Sleep(300 * time.Millisecond)
		f.send(control.Event{Kind: control.EventInput})
		require.False(t, tripped(g), "input in the settle window")

		require.NoError(t, g.begin(), "close_window runs")
		g.settle(3, 10)
		time.Sleep(300 * time.Millisecond) // 600 ms after Resume
		f.send(control.Event{Kind: control.EventInput})
		require.ErrorIs(t, g.lossErr(), domain.ErrUserTakeover)
	})
}

func TestGuardPauseKeepsOtherChecks(t *testing.T) {
	for name, tc := range map[string]struct {
		resume bool
		ev     control.Event
		want   error
	}{
		"lock while paused":         {false, control.Event{Kind: control.EventLocked}, domain.ErrDesktopLocked},
		"focus while paused":        {false, stateEvent(control.EventState, 3, 11), domain.ErrFocusChanged},
		"disconnect while paused":   {false, control.Event{Kind: control.EventDisconnected, Err: control.ErrClosed}, domain.ErrSessionLost},
		"lock while settling":       {true, control.Event{Kind: control.EventLocked}, domain.ErrDesktopLocked},
		"focus while settling":      {true, stateEvent(control.EventState, 3, 11), domain.ErrFocusChanged},
		"disconnect while settling": {true, control.Event{Kind: control.EventEnd, Err: control.ErrClosed}, domain.ErrSessionLost},
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				g, f := startFake(t, 10)
				require.NoError(t, g.begin())
				g.settle(2, 10)
				g.pause()
				if tc.resume {
					g.resume()
				}
				f.send(tc.ev)
				require.ErrorIs(t, g.lossErr(), tc.want)
			})
		})
	}
}

func TestGuardCloseDoesNotTrip(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		g := startGuard(streamFrom(t, feed{}), stateEvent(control.EventReset, 1, 10))
		require.NoError(t, g.close())
		require.False(t, tripped(g))
		require.NoError(t, g.lossErr())
	})
}
