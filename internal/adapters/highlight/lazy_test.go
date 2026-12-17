package highlight

import (
	"context"
	"errors"
	"testing"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"

	"bnema.dev/nefervox/internal/domain"
	highlightmocks "bnema.dev/nefervox/internal/mocks/highlight"
)

var ring = domain.Highlight{Output: "DP-1", Rect: domain.Rect{X: 10, Y: 10, W: 100, H: 50}}

func lazyWith(t *testing.T) (*Lazy, *highlightmocks.MockSurface, *int) {
	t.Helper()
	s := highlightmocks.NewMockSurface(t)
	starts := 0
	return newLazy(func() Surface { starts++; return s }), s, &starts
}

// waiting starts a Wait and lets it block; the channel gets its result.
func waiting(l *Lazy) chan error {
	done := make(chan error, 1)
	go func() { done <- l.Wait(context.Background()) }()
	synctest.Wait()
	return done
}

func TestLazyStartsOnFirstShow(t *testing.T) {
	l, s, starts := lazyWith(t)
	require.NoError(t, l.Clear())
	l.ClearAfter(time.Second)
	require.NoError(t, l.Wait(t.Context()), "nothing shown")
	require.Zero(t, *starts)

	s.EXPECT().Show(mock.Anything, ring).Return(nil).Twice()
	require.NoError(t, l.Show(t.Context(), ring))
	require.NoError(t, l.Show(t.Context(), ring))
	require.Equal(t, 1, *starts)
	s.EXPECT().Close().Return(nil).Once()
	require.NoError(t, l.Close())
}

func TestLazyCloseWithoutShow(t *testing.T) {
	l, _, starts := lazyWith(t)
	require.NoError(t, l.Close())
	require.Zero(t, *starts)
}

func TestLazyClearsAfterLinger(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		l, s, _ := lazyWith(t)
		s.EXPECT().Show(mock.Anything, ring).Return(nil).Once()
		require.NoError(t, l.Show(t.Context(), ring))
		l.ClearAfter(6 * time.Second)
		done := waiting(l)

		time.Sleep(6*time.Second - time.Millisecond)
		synctest.Wait()
		require.Empty(t, done, "still shown before the linger ends")

		s.EXPECT().Clear().Return(nil).Once()
		time.Sleep(time.Millisecond)
		synctest.Wait()
		require.NoError(t, <-done)
		s.EXPECT().Close().Return(nil).Once()
		require.NoError(t, l.Close())
	})
}

func TestLazyShowCancelsPendingClear(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		l, s, _ := lazyWith(t)
		s.EXPECT().Show(mock.Anything, ring).Return(nil).Twice()
		require.NoError(t, l.Show(t.Context(), ring))
		l.ClearAfter(6 * time.Second)
		time.Sleep(3 * time.Second)
		require.NoError(t, l.Show(t.Context(), ring)) // the next command
		time.Sleep(time.Minute)
		synctest.Wait()
		done := waiting(l)
		require.Empty(t, done, "the new highlight stays") // no Clear expected

		// Its own linger starts with its command's ClearAfter.
		s.EXPECT().Clear().Return(nil).Once()
		l.ClearAfter(time.Second)
		time.Sleep(time.Second)
		synctest.Wait()
		require.NoError(t, <-done)
		s.EXPECT().Close().Return(nil).Once()
		require.NoError(t, l.Close())
	})
}

func TestLazyClearAndCloseCancelPendingClear(t *testing.T) {
	for name, end := range map[string]func(*Lazy, *highlightmocks.MockSurface) error{
		"clear": func(l *Lazy, s *highlightmocks.MockSurface) error {
			s.EXPECT().Clear().Return(nil).Once()
			return l.Clear()
		},
		"close": func(l *Lazy, s *highlightmocks.MockSurface) error {
			s.EXPECT().Close().Return(nil).Once()
			return l.Close()
		},
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				l, s, _ := lazyWith(t)
				s.EXPECT().Show(mock.Anything, ring).Return(nil).Once()
				require.NoError(t, l.Show(t.Context(), ring))
				l.ClearAfter(6 * time.Second)
				done := waiting(l)
				require.NoError(t, end(l, s))
				require.NoError(t, <-done)
				time.Sleep(time.Minute) // the canceled removal never runs
				synctest.Wait()
			})
		})
	}
}

func TestLazyWaitCanceled(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		l, s, _ := lazyWith(t)
		s.EXPECT().Show(mock.Anything, ring).Return(nil).Once()
		require.NoError(t, l.Show(t.Context(), ring))
		ctx, cancel := context.WithCancel(t.Context())
		cancel() // Ctrl+C
		require.ErrorIs(t, l.Wait(ctx), context.Canceled)
		s.EXPECT().Close().Return(nil).Once()
		require.NoError(t, l.Close())
	})
}

func TestLazyFailedShowShowsNothing(t *testing.T) {
	l, s, _ := lazyWith(t)
	s.EXPECT().Show(mock.Anything, ring).Return(errors.New("no output")).Once()
	require.Error(t, l.Show(t.Context(), ring))
	require.NoError(t, l.Wait(t.Context()))
	s.EXPECT().Close().Return(nil).Once()
	require.NoError(t, l.Close())
}
