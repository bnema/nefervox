package core

import (
	"context"
	"errors"
	"io"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"bnema.dev/nefervox/internal/domain"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"
)

func TestLiveMailboxAndCap(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := &liveRecord{}
		release := make(chan struct{})
		f.hook = func(ctx context.Context, text string) error {
			if text == "first" {
				<-release
			}
			return nil
		}
		l := newLiveTyper(context.Background(), newLiveText(t, f))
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
		require.NoError(t, l.close(context.Background(), false))
		require.Equal(t, "final ", f.typed)
		require.True(t, f.closed)
	})
}

func TestLiveSessionFinalAndEmpty(t *testing.T) {
	for _, final := range []string{"a b c d", " \n "} {
		synctest.Test(t, func(t *testing.T) {
			f := newFixture(t)
			live := &liveRecord{}
			f.s.Live = newLiveSink(t, newLiveText(t, live), nil)
			f.s.TrailingSpace = true
			reader, writer := io.Pipe()
			defer func() { _ = reader.Close() }() // io.Pipe Close never fails
			defer func() { _ = writer.Close() }()
			f.rec.EXPECT().PCM().Return(reader)
			f.rec.EXPECT().Stop().Run(func() { _ = writer.Close() }).Return(f.audio(), nil)
			cmds := make(chan domain.Command, 1)
			f.s.Streamer = newStreamer(t, func(_ context.Context, r io.Reader, _ string, update func(string)) (string, error) {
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
		live := &liveRecord{hook: func(context.Context, string) error { return errors.New("keyboard failed") }}
		f.s.Live = newLiveSink(t, newLiveText(t, live), nil)
		reader, writer := io.Pipe()
		defer func() { _ = reader.Close() }() // io.Pipe Close never fails
		defer func() { _ = writer.Close() }()
		f.rec.EXPECT().PCM().Return(reader)
		f.rec.EXPECT().Stop().Run(func() { _ = writer.Close() }).Return(f.audio(), nil)
		cmds := make(chan domain.Command, 1)
		f.s.Streamer = newStreamer(t, func(_ context.Context, r io.Reader, _ string, u func(string)) (string, error) {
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
				live := &liveRecord{}
				ctx, cancel := context.WithCancel(context.Background())
				defer cancel()
				live.hook = func(ctx context.Context, text string) error {
					if text == "final" {
						<-ctx.Done()
						return ctx.Err()
					}
					return nil
				}
				f.s.Live = newLiveSink(t, newLiveText(t, live), nil)
				reader, writer := io.Pipe()
				defer func() { _ = reader.Close() }() // io.Pipe Close never fails
				defer func() { _ = writer.Close() }()
				f.rec.EXPECT().PCM().Return(reader)
				cmds := make(chan domain.Command, 1)
				if phase == "final" {
					f.rec.EXPECT().Stop().Run(func() { _ = writer.Close() }).Return(f.audio(), nil)
				} else {
					f.rec.EXPECT().Cancel().Run(func() { _ = writer.Close() })
				}
				f.s.Streamer = newStreamer(t, func(_ context.Context, r io.Reader, _ string, u func(string)) (string, error) {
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
				err := f.s.Run(ctx, cmds)
				require.ErrorIs(t, err, domain.ErrCanceled)
				if phase == "parent" {
					require.Equal(t, []string{"partial"}, live.calls)
				} else {
					require.Equal(t, "", live.typed)
					require.Equal(t, "", live.calls[len(live.calls)-1])
					require.NoError(t, live.ctxErrs[len(live.ctxErrs)-1], "erase must get a live context")
					require.NotContains(t, err.Error(), "erase dictated text")
				}
				require.True(t, live.closed)
			})
		})
	}
}

func TestLiveEraseBoundScalesWithText(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newFixture(t)
		typed := strings.Repeat("é", 4000) // 4000 runes (8000 bytes): 5s + 40s
		var eraseFor time.Duration
		live := &liveRecord{hook: func(ctx context.Context, text string) error {
			if text == "" {
				start := time.Now()
				<-ctx.Done()
				eraseFor = time.Since(start)
			}
			return nil
		}}
		f.s.Live = newLiveSink(t, newLiveText(t, live), nil)
		f.s.Streamer = newStreamer(t, func(ctx context.Context, _ io.Reader, _ string, u func(string)) (string, error) {
			u(typed)
			<-ctx.Done()
			return "", ctx.Err()
		})
		f.rec.EXPECT().PCM().Return(strings.NewReader(""))
		f.rec.EXPECT().Cancel().Return()
		cmds := make(chan domain.Command, 1)
		go func() {
			synctest.Wait()
			cmds <- domain.CommandCancel
		}()
		err := f.s.Run(context.Background(), cmds)
		require.ErrorIs(t, err, domain.ErrCanceled)
		require.ErrorIs(t, err, context.DeadlineExceeded)
		require.Equal(t, 45*time.Second, eraseFor)
	})
}

func TestLiveOpenFailureFinalOnly(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newFixture(t)
		f.s.Live = newLiveSink(t, nil, errors.New("no keyboard"))
		f.rec.EXPECT().PCM().Return(strings.NewReader(""))
		f.rec.EXPECT().Stop().Return(f.audio(), nil)
		f.s.Streamer = newStreamer(t, func(_ context.Context, r io.Reader, _ string, _ func(string)) (string, error) {
			_, _ = io.ReadAll(r)
			return "final", nil
		})
		f.sink.EXPECT().Insert(mock.Anything, "final").Return(nil)
		require.NoError(t, f.s.Run(context.Background(), toggled()))
	})
}

func TestLiveCapBoundaryAndTaintedCancel(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := &liveRecord{}
		l := newLiveTyper(context.Background(), newLiveText(t, f))
		l.update(strings.Repeat("x", 32))
		synctest.Wait()
		l.update("replacement")
		synctest.Wait()
		require.Equal(t, "replacement", f.typed)
		require.NoError(t, l.close(context.Background(), false))
	})
	synctest.Test(t, func(t *testing.T) {
		f := &liveRecord{hook: func(context.Context, string) error { return errors.New("broken") }}
		l := newLiveTyper(context.Background(), newLiveText(t, f))
		l.update("first")
		synctest.Wait()
		l.update("second")
		synctest.Wait()
		require.NoError(t, l.close(context.Background(), true))
		require.Equal(t, []string{"first"}, f.calls)
	})
}

func TestLiveEraseInterruptedByParent(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		parent, cancel := context.WithCancel(context.Background())
		f := &liveRecord{hook: func(ctx context.Context, _ string) error {
			cancel()
			<-ctx.Done()
			return ctx.Err()
		}}
		l := newLiveTyper(parent, newLiveText(t, f))
		err := l.close(parent, true)
		require.ErrorIs(t, err, context.Canceled)
		require.ErrorContains(t, err, "erase dictated text:")
		require.Equal(t, []string{""}, f.calls)
		require.NoError(t, f.ctxErrs[0], "erase must start with a live context")
		require.True(t, f.closed)
	})
}

func TestLiveCleanupErrorsJoinedOnCancel(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		eraseErr := errors.New("erase failed")
		closeErr := errors.New("close failed")
		f := newFixture(t)
		live := &liveRecord{closeErr: closeErr, hook: func(context.Context, string) error { return eraseErr }}
		f.s.Live = newLiveSink(t, newLiveText(t, live), nil)
		f.s.Streamer = newStreamer(t, func(ctx context.Context, _ io.Reader, _ string, _ func(string)) (string, error) {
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
			live := &liveRecord{hook: func(context.Context, string) error { return errors.New("tainted") }}
			f.s.Live = newLiveSink(t, newLiveText(t, live), nil)
			f.rec.EXPECT().PCM().Return(strings.NewReader(""))
			f.rec.EXPECT().Stop().Return(f.audio(), nil)
			f.s.Streamer = newStreamer(t, func(_ context.Context, r io.Reader, _ string, _ func(string)) (string, error) {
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
