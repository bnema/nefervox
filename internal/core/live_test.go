package core

import (
	"context"
	"errors"
	"io"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"

	"bnema.dev/nefervox/internal/domain"
	"bnema.dev/nefervox/internal/ports"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"
)

type fakeLive struct {
	t        *testing.T
	typed    string
	calls    []string
	hook     func(context.Context, string) error
	active   atomic.Bool
	closed   bool
	closeErr error
}

func (f *fakeLive) Set(ctx context.Context, text string) error {
	if !f.active.CompareAndSwap(false, true) {
		f.t.Error("concurrent Set")
	}
	defer f.active.Store(false)
	f.calls = append(f.calls, text)
	if f.hook != nil {
		if err := f.hook(ctx, text); err != nil {
			return err
		}
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	f.typed = text
	return nil
}
func (f *fakeLive) Typed() string { return f.typed }
func (f *fakeLive) Close() error  { f.closed = true; return f.closeErr }

type liveSinkFunc func(context.Context) (ports.LiveText, error)

func (f liveSinkFunc) Open(ctx context.Context) (ports.LiveText, error) { return f(ctx) }

func TestLiveMailboxAndCap(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := &fakeLive{t: t}
		release := make(chan struct{})
		f.hook = func(ctx context.Context, text string) error {
			if text == "first" {
				<-release
			}
			return nil
		}
		l := newLiveTyper(context.Background(), f)
		l.update("first")
		synctest.Wait()
		l.update("obsolete")
		l.update(strings.Repeat("x", 40))
		close(release)
		synctest.Wait()
		require.Equal(t, []string{"first", strings.Repeat("x", 40)}, f.calls)
		l.update("skip")
		synctest.Wait()
		require.Len(t, f.calls, 2)
		require.NoError(t, l.final(context.Background(), "final "))
		l.close(context.Background(), false)
		require.Equal(t, "final ", f.typed)
		require.True(t, f.closed)
	})
}

func TestLiveSessionFinalAndEmpty(t *testing.T) {
	for _, final := range []string{"a b c d", " \n "} {
		synctest.Test(t, func(t *testing.T) {
			f := newFixture(t)
			live := &fakeLive{t: t}
			f.s.Live = liveSinkFunc(func(context.Context) (ports.LiveText, error) { return live, nil })
			f.s.TrailingSpace = true
			reader, writer := io.Pipe()
			defer reader.Close()
			defer writer.Close()
			f.rec.EXPECT().PCM().Return(reader)
			f.rec.EXPECT().Stop().Run(func() { _ = writer.Close() }).Return(f.audio(), nil)
			cmds := make(chan domain.Command, 1)
			f.s.Streamer = streamFunc(func(_ context.Context, r io.Reader, _ string, update func(string)) (string, error) {
				update("a b")
				_, _ = io.ReadAll(r)
				return final, nil
			})
			go func() { synctest.Wait(); cmds <- domain.CommandToggle }()
			err := f.s.Run(context.Background(), cmds)
			if domain.Normalize(final) == "" {
				require.ErrorIs(t, err, domain.ErrNoSpeech)
				require.Equal(t, "", live.typed)
			} else {
				require.NoError(t, err)
				require.Equal(t, []string{"a b", "a b c d "}, live.calls)
			}
			require.True(t, live.closed)
		})
	}
}

func TestLiveTaintFallback(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newFixture(t)
		live := &fakeLive{t: t, hook: func(context.Context, string) error { return errors.New("keyboard failed") }}
		f.s.Live = liveSinkFunc(func(context.Context) (ports.LiveText, error) { return live, nil })
		reader, writer := io.Pipe()
		defer reader.Close()
		defer writer.Close()
		f.rec.EXPECT().PCM().Return(reader)
		f.rec.EXPECT().Stop().Run(func() { _ = writer.Close() }).Return(f.audio(), nil)
		cmds := make(chan domain.Command, 1)
		f.s.Streamer = streamFunc(func(_ context.Context, r io.Reader, _ string, u func(string)) (string, error) {
			u("partial")
			_, _ = io.ReadAll(r)
			return "final", nil
		})
		go func() { synctest.Wait(); cmds <- domain.CommandToggle }()
		f.fb.EXPECT().Insert(mock.Anything, "final").Return(nil)
		require.ErrorContains(t, f.s.Run(context.Background(), cmds), "typing failed, text copied to clipboard")
		require.Equal(t, []string{"partial"}, live.calls)
		require.True(t, live.closed)
	})
}

func TestLiveCancel(t *testing.T) {
	for _, phase := range []string{"recording", "final", "parent"} {
		t.Run(phase, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				f := newFixture(t)
				live := &fakeLive{t: t}
				ctx, cancel := context.WithCancel(context.Background())
				defer cancel()
				live.hook = func(ctx context.Context, text string) error {
					if text == "final" {
						<-ctx.Done()
						return ctx.Err()
					}
					if text == "" {
						require.NoError(t, ctx.Err())
					}
					return nil
				}
				f.s.Live = liveSinkFunc(func(context.Context) (ports.LiveText, error) { return live, nil })
				reader, writer := io.Pipe()
				defer reader.Close()
				defer writer.Close()
				f.rec.EXPECT().PCM().Return(reader)
				cmds := make(chan domain.Command, 1)
				if phase == "final" {
					f.rec.EXPECT().Stop().Run(func() { _ = writer.Close() }).Return(f.audio(), nil)
				} else {
					f.rec.EXPECT().Cancel().Run(func() { _ = writer.Close() })
				}
				f.s.Streamer = streamFunc(func(_ context.Context, r io.Reader, _ string, u func(string)) (string, error) {
					u("partial")
					_, _ = io.ReadAll(r)
					return "final", nil
				})
				go func() {
					synctest.Wait()
					if phase == "final" {
						cmds <- domain.CommandToggle
						synctest.Wait()
					}
					if phase == "parent" {
						cancel()
					} else {
						cmds <- domain.CommandCancel
					}
				}()
				require.ErrorIs(t, f.s.Run(ctx, cmds), domain.ErrCanceled)
				if phase == "parent" {
					require.Equal(t, []string{"partial"}, live.calls)
				} else {
					require.Equal(t, "", live.typed)
					require.Equal(t, "", live.calls[len(live.calls)-1])
				}
				require.True(t, live.closed)
			})
		})
	}
}

func TestLiveOpenFailureFinalOnly(t *testing.T) {
	f := newFixture(t)
	f.s.Live = liveSinkFunc(func(context.Context) (ports.LiveText, error) { return nil, errors.New("no keyboard") })
	f.rec.EXPECT().PCM().Return(strings.NewReader(""))
	f.rec.EXPECT().Stop().Return(f.audio(), nil)
	f.s.Streamer = streamFunc(func(_ context.Context, r io.Reader, _ string, _ func(string)) (string, error) {
		_, _ = io.ReadAll(r)
		return "final", nil
	})
	f.sink.EXPECT().Insert(mock.Anything, "final").Return(nil)
	require.NoError(t, f.s.Run(context.Background(), toggled()))
}

func TestLiveCapBoundaryAndTaintedCancel(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := &fakeLive{t: t}
		l := newLiveTyper(context.Background(), f)
		l.update(strings.Repeat("x", 32))
		synctest.Wait()
		l.update("replacement")
		synctest.Wait()
		require.Equal(t, "replacement", f.typed)
		l.close(context.Background(), false)
	})
	synctest.Test(t, func(t *testing.T) {
		f := &fakeLive{t: t, hook: func(context.Context, string) error { return errors.New("broken") }}
		l := newLiveTyper(context.Background(), f)
		l.update("first")
		synctest.Wait()
		l.update("second")
		synctest.Wait()
		l.close(context.Background(), true)
		require.Equal(t, []string{"first"}, f.calls)
	})
}

func TestLiveEraseInterruptedByParent(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		parent, cancel := context.WithCancel(context.Background())
		f := &fakeLive{t: t, hook: func(ctx context.Context, text string) error {
			require.Equal(t, "", text)
			require.NoError(t, ctx.Err())
			cancel()
			<-ctx.Done()
			return ctx.Err()
		}}
		l := newLiveTyper(parent, f)
		err := l.close(parent, true)
		require.ErrorIs(t, err, context.Canceled)
		require.ErrorContains(t, err, "erase dictated text:")
		require.Equal(t, []string{""}, f.calls)
		require.True(t, f.closed)
	})
}

func TestLiveCleanupErrorsJoinedOnCancel(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		eraseErr := errors.New("erase failed")
		closeErr := errors.New("close failed")
		f := newFixture(t)
		live := &fakeLive{t: t, closeErr: closeErr, hook: func(context.Context, string) error { return eraseErr }}
		f.s.Live = liveSinkFunc(func(context.Context) (ports.LiveText, error) { return live, nil })
		f.s.Streamer = streamFunc(func(ctx context.Context, _ io.Reader, _ string, _ func(string)) (string, error) {
			<-ctx.Done()
			return "", ctx.Err()
		})
		f.rec.EXPECT().PCM().Return(strings.NewReader(""))
		f.rec.EXPECT().Cancel().Return()
		cmds := make(chan domain.Command, 1)
		cmds <- domain.CommandCancel
		err := f.s.Run(context.Background(), cmds)
		require.ErrorIs(t, err, domain.ErrCanceled)
		require.ErrorIs(t, err, eraseErr)
		require.ErrorIs(t, err, closeErr)
		require.ErrorContains(t, err, "erase dictated text:")
		require.True(t, live.closed)
	})
}

func TestLiveFallbackCancel(t *testing.T) {
	for _, blocking := range []bool{true, false} {
		synctest.Test(t, func(t *testing.T) {
			f := newFixture(t)
			live := &fakeLive{t: t, hook: func(context.Context, string) error { return errors.New("tainted") }}
			f.s.Live = liveSinkFunc(func(context.Context) (ports.LiveText, error) { return live, nil })
			f.rec.EXPECT().PCM().Return(strings.NewReader(""))
			f.rec.EXPECT().Stop().Return(f.audio(), nil)
			f.s.Streamer = streamFunc(func(_ context.Context, r io.Reader, _ string, _ func(string)) (string, error) {
				_, _ = io.ReadAll(r)
				return "final", nil
			})
			cmds := toggled()
			f.fb.EXPECT().Insert(mock.Anything, "final").RunAndReturn(func(ctx context.Context, _ string) error {
				cmds <- domain.CommandCancel
				if blocking {
					<-ctx.Done()
					return ctx.Err()
				}
				return nil
			})
			require.ErrorIs(t, f.s.Run(context.Background(), cmds), domain.ErrCanceled)
			require.Len(t, live.calls, 1) // no erase after taint
			require.True(t, live.closed)
		})
	}
}
