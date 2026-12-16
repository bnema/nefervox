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
	portsmocks "bnema.dev/nefervox/internal/mocks/ports"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"
)

// errNotCalled marks a captured ctx error whose Set never ran.
var errNotCalled = errors.New("not called")

func TestLiveMailboxAndCap(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		x40 := strings.Repeat("x", 40)
		var typed string
		text := portsmocks.NewMockLiveText(t)
		apply := typingInto(t, text, &typed)
		release := make(chan struct{})
		text.EXPECT().Set(mock.Anything, "first").RunAndReturn(func(ctx context.Context, s string) error {
			<-release
			return apply(ctx, s)
		}).Once()
		// "obsolete" is replaced in the mailbox; "skip" exceeds the cap.
		text.EXPECT().Set(mock.Anything, x40).RunAndReturn(apply).Once()
		text.EXPECT().Set(mock.Anything, "final ").RunAndReturn(apply).Once()
		skipped := forbidSet(text, "skip")
		text.EXPECT().Close().Return(nil).Once()
		l := newLiveTyper(context.Background(), text, 0)
		l.update("first")
		synctest.Wait()
		l.update("obsolete")
		l.update(x40)
		close(release)
		synctest.Wait()
		afterRelease := typed
		l.update("skip")
		synctest.Wait()
		afterSkip := typed
		finalErr := l.final(context.Background(), "final ")
		require.NoError(t, l.close(context.Background(), false))
		require.Equal(t, x40, afterRelease, "the newest interim replaces the queued one")
		require.False(t, *skipped, "an interim over the backspace cap is skipped")
		require.Equal(t, x40, afterSkip)
		require.NoError(t, finalErr)
		require.Equal(t, "final ", typed)
	})
}

func TestLiveSessionFinalAndEmpty(t *testing.T) {
	for _, final := range []string{"a b c d", " \n "} {
		synctest.Test(t, func(t *testing.T) {
			f := newFixture(t)
			var typed string
			live := portsmocks.NewMockLiveText(t)
			apply := typingInto(t, live, &typed)
			live.EXPECT().Set(mock.Anything, "a b").RunAndReturn(apply).Once()
			want := "a b c d "
			if domain.Normalize(final) == "" {
				want = "" // the empty final clears the interim
			}
			live.EXPECT().Set(mock.Anything, want).RunAndReturn(func(ctx context.Context, s string) error {
				time.Sleep(100 * time.Millisecond) // asserted in StopToFinal
				return apply(ctx, s)
			}).Once()
			live.EXPECT().Close().Return(nil).Once()
			f.s.Live = newLiveSink(t, live, nil)
			f.s.TrailingSpace = true
			reader, writer := io.Pipe()
			defer func() { _ = reader.Close() }() // io.Pipe Close never fails
			defer func() { _ = writer.Close() }()
			f.rec.EXPECT().PCM().Return(reader)
			f.rec.EXPECT().Stop().Run(func() { _ = writer.Close() }).Return(f.audio(), nil)
			cmds := make(chan domain.Press, 1)
			f.s.Streamer = newStreamer(t, func(_ context.Context, r io.Reader, _ string, update func(string)) (string, error) {
				update("a b")
				_, _ = io.ReadAll(r)
				return final, nil
			})
			go func() { synctest.Wait(); cmds <- domain.Press{Cmd: domain.CommandToggle} }()
			err := f.s.Run(context.Background(), cmds)
			stats := Stats{
				StopToFinal: 100 * time.Millisecond, Source: "stream",
				TypedRunes: 3, FinalRunes: 8, PrefixRunes: 3, FinalInsertRunes: 5,
			}
			if want == "" {
				require.ErrorIs(t, err, domain.ErrNoSpeech)
				// An empty final only erases: nothing is delivered.
				stats = Stats{Source: "stream", TypedRunes: 3, FinalBackspaces: 3}
			} else {
				require.NoError(t, err)
			}
			require.Equal(t, want, typed)
			require.Equal(t, stats, f.s.Stats())
		})
	}
}

func TestLiveTaintFallback(t *testing.T) {
	for _, focusLost := range []bool{false, true} {
		t.Run(map[bool]string{false: "taint", true: "focus change wins over taint"}[focusLost], func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				f := newFixture(t)
				changed := make(chan struct{})
				if focusLost {
					var watchCtx context.Context
					f.s.Focus = newFocus(t, changed, &watchCtx)
				}
				var typed string
				live := portsmocks.NewMockLiveText(t)
				typingInto(t, live, &typed)
				// The failed interim taints the typer: no final Set, no erase.
				live.EXPECT().Set(mock.Anything, "partial").Return(errors.New("keyboard failed")).Once()
				finalTyped, erased := forbidSet(live, "final"), forbidSet(live, "")
				live.EXPECT().Close().Return(nil).Once()
				f.s.Live = newLiveSink(t, live, nil)
				reader, writer := io.Pipe()
				defer func() { _ = reader.Close() }() // io.Pipe Close never fails
				defer func() { _ = writer.Close() }()
				f.rec.EXPECT().PCM().Return(reader)
				f.rec.EXPECT().Stop().Run(func() { _ = writer.Close() }).Return(f.audio(), nil)
				cmds := make(chan domain.Press, 1)
				f.s.Streamer = newStreamer(t, func(_ context.Context, r io.Reader, _ string, u func(string)) (string, error) {
					u("partial")
					_, _ = io.ReadAll(r)
					return "final", nil
				})
				go func() {
					synctest.Wait()
					if focusLost {
						close(changed)
						synctest.Wait()
					}
					cmds <- domain.Press{Cmd: domain.CommandToggle}
				}()
				f.fb.EXPECT().Insert(mock.Anything, "final").RunAndReturn(func(context.Context, string) error {
					time.Sleep(100 * time.Millisecond) // asserted in StopToFinal
					return nil
				}).Once() // clipboard used
				err := f.s.Run(context.Background(), cmds)
				// The failed interim applied nothing; the planned final types it all.
				require.Equal(t, Stats{
					StopToFinal: 100 * time.Millisecond, Source: "stream",
					FinalRunes: 5, FinalInsertRunes: 5,
				}, f.s.Stats())
				require.False(t, *finalTyped, "no final Set after a taint")
				require.False(t, *erased, "no erase after a taint")
				// A focus change after a taint wins: set checks focus before
				// taint, so the final reports the focus error. Either way the
				// text goes to the clipboard and nothing is erased.
				want := map[bool]string{false: "typing failed", true: "focus changed"}[focusLost]
				require.ErrorContains(t, err, want+", text copied to clipboard")
			})
		})
	}
}

func TestLiveCancel(t *testing.T) {
	for _, phase := range []string{"recording", "final", "parent"} {
		t.Run(phase, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				f := newFixture(t)
				ctx, cancel := context.WithCancel(context.Background())
				defer cancel()
				var typed string
				eraseCtxErr := errNotCalled
				live := portsmocks.NewMockLiveText(t)
				apply := typingInto(t, live, &typed)
				live.EXPECT().Set(mock.Anything, "partial").RunAndReturn(apply).Once()
				if phase == "final" {
					live.EXPECT().Set(mock.Anything, "final").RunAndReturn(blockUntilDone).Once()
				}
				erasedOnParent := new(bool)
				if phase == "parent" {
					erasedOnParent = forbidSet(live, "")
				} else {
					live.EXPECT().Set(mock.Anything, "").RunAndReturn(func(ctx context.Context, s string) error {
						eraseCtxErr = ctx.Err()
						return apply(ctx, s)
					}).Once()
				}
				live.EXPECT().Close().Return(nil).Once()
				f.s.Live = newLiveSink(t, live, nil)
				reader, writer := io.Pipe()
				defer func() { _ = reader.Close() }() // io.Pipe Close never fails
				defer func() { _ = writer.Close() }()
				f.rec.EXPECT().PCM().Return(reader)
				cmds := make(chan domain.Press, 1)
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
						cmds <- domain.Press{Cmd: domain.CommandToggle}
						synctest.Wait()
					}
					if phase == "parent" {
						cancel()
					} else {
						cmds <- domain.Press{Cmd: domain.CommandCancel}
					}
				}()
				err := f.s.Run(ctx, cmds)
				require.ErrorIs(t, err, domain.ErrCanceled)
				if phase == "parent" {
					require.False(t, *erasedOnParent, "a parent cancel must not erase")
					require.Equal(t, "partial", typed)
				} else {
					require.NoError(t, eraseCtxErr, "erase must get a live context")
					require.Equal(t, "", typed)
					require.NotContains(t, err.Error(), "erase dictated text")
				}
			})
		})
	}
}

func TestLiveEraseBoundScalesWithText(t *testing.T) {
	cases := []struct {
		name  string
		runes int
		delay time.Duration
		want  time.Duration
	}{
		{"no delay", 4000, 0, 45 * time.Second},                      // 5s + 4000*10ms
		{"50ms delay", 400, 50 * time.Millisecond, 29 * time.Second}, // 5s + 400*60ms
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				f := newFixture(t)
				long := strings.Repeat("é", tc.runes) // multi-byte: the bound counts runes
				var typed string
				var eraseFor time.Duration
				live := portsmocks.NewMockLiveText(t)
				apply := typingInto(t, live, &typed)
				live.EXPECT().Set(mock.Anything, long).RunAndReturn(apply).Once()
				live.EXPECT().Set(mock.Anything, "").RunAndReturn(func(ctx context.Context, _ string) error {
					start := time.Now()
					<-ctx.Done()
					eraseFor = time.Since(start)
					return ctx.Err()
				}).Once()
				live.EXPECT().Close().Return(nil).Once()
				f.s.Live = newLiveSink(t, live, nil)
				f.s.TypeDelay = tc.delay
				f.s.Streamer = newStreamer(t, func(ctx context.Context, _ io.Reader, _ string, u func(string)) (string, error) {
					u(long)
					<-ctx.Done()
					return "", ctx.Err()
				})
				f.rec.EXPECT().PCM().Return(strings.NewReader(""))
				f.rec.EXPECT().Cancel().Return()
				cmds := make(chan domain.Press, 1)
				go func() {
					synctest.Wait()
					cmds <- domain.Press{Cmd: domain.CommandCancel}
				}()
				err := f.s.Run(context.Background(), cmds)
				require.Equal(t, tc.want, eraseFor, "erase bound for %d runes at %v delay", tc.runes, tc.delay)
				require.ErrorIs(t, err, domain.ErrCanceled)
				require.ErrorIs(t, err, context.DeadlineExceeded)
			})
		})
	}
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
		x32 := strings.Repeat("x", 32)
		var typed string
		text := portsmocks.NewMockLiveText(t)
		apply := typingInto(t, text, &typed)
		text.EXPECT().Set(mock.Anything, x32).RunAndReturn(apply).Once()
		// Exactly 32 backspaces is still within the cap.
		text.EXPECT().Set(mock.Anything, "replacement").RunAndReturn(apply).Once()
		text.EXPECT().Close().Return(nil).Once()
		l := newLiveTyper(context.Background(), text, 0)
		l.update(x32)
		synctest.Wait()
		l.update("replacement")
		synctest.Wait()
		require.NoError(t, l.close(context.Background(), false))
		require.Equal(t, "replacement", typed)
	})
	synctest.Test(t, func(t *testing.T) {
		x33 := strings.Repeat("x", 33)
		var typed string
		text := portsmocks.NewMockLiveText(t)
		apply := typingInto(t, text, &typed)
		text.EXPECT().Set(mock.Anything, x33).RunAndReturn(apply).Once()
		// 33 backspaces exceeds the cap: the interim is skipped.
		replaced := forbidSet(text, "replacement")
		text.EXPECT().Close().Return(nil).Once()
		l := newLiveTyper(context.Background(), text, 0)
		l.update(x33)
		synctest.Wait()
		l.update("replacement")
		synctest.Wait()
		require.NoError(t, l.close(context.Background(), false))
		require.False(t, *replaced, "an interim over the backspace cap must be skipped")
		require.Equal(t, x33, typed)
	})
	synctest.Test(t, func(t *testing.T) {
		var typed string
		text := portsmocks.NewMockLiveText(t)
		typingInto(t, text, &typed)
		// The failure taints the typer: no "second" and no erase.
		text.EXPECT().Set(mock.Anything, "first").Return(errors.New("broken")).Once()
		second, erased := forbidSet(text, "second"), forbidSet(text, "")
		text.EXPECT().Close().Return(nil).Once()
		l := newLiveTyper(context.Background(), text, 0)
		l.update("first")
		synctest.Wait()
		l.update("second")
		synctest.Wait()
		err := l.close(context.Background(), true)
		require.False(t, *second, "no interim Set after a taint")
		require.False(t, *erased, "no erase after a taint")
		require.NoError(t, err)
	})
}

func TestLiveEraseInterruptedByParent(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		parent, cancel := context.WithCancel(context.Background())
		var typed string
		eraseCtxErr := errNotCalled
		text := portsmocks.NewMockLiveText(t)
		typingInto(t, text, &typed)
		text.EXPECT().Set(mock.Anything, "").RunAndReturn(func(ctx context.Context, s string) error {
			eraseCtxErr = ctx.Err()
			cancel()
			return blockUntilDone(ctx, s)
		}).Once()
		text.EXPECT().Close().Return(nil).Once()
		l := newLiveTyper(parent, text, 0)
		err := l.close(parent, true)
		require.NoError(t, eraseCtxErr, "erase must start with a live context")
		require.ErrorIs(t, err, context.Canceled)
		require.ErrorContains(t, err, "erase dictated text:")
	})
}

func TestLiveCleanupErrorsJoinedOnCancel(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		eraseErr := errors.New("erase failed")
		closeErr := errors.New("close failed")
		f := newFixture(t)
		var typed string
		live := portsmocks.NewMockLiveText(t)
		typingInto(t, live, &typed)
		live.EXPECT().Set(mock.Anything, "").Return(eraseErr).Once()
		live.EXPECT().Close().Return(closeErr).Once()
		f.s.Live = newLiveSink(t, live, nil)
		f.s.Streamer = newStreamer(t, func(ctx context.Context, _ io.Reader, _ string, _ func(string)) (string, error) {
			<-ctx.Done()
			return "", ctx.Err()
		})
		f.rec.EXPECT().PCM().Return(strings.NewReader(""))
		f.rec.EXPECT().Cancel().Return()
		cmds := make(chan domain.Press, 1)
		cmds <- domain.Press{Cmd: domain.CommandCancel}
		err := f.s.Run(context.Background(), cmds)
		require.ErrorIs(t, err, domain.ErrCanceled)
		require.ErrorIs(t, err, eraseErr)
		require.ErrorIs(t, err, closeErr)
		require.ErrorContains(t, err, "erase dictated text:")
	})
}

func TestLiveFallbackCancel(t *testing.T) {
	for _, blocking := range []bool{true, false} {
		synctest.Test(t, func(t *testing.T) {
			f := newFixture(t)
			var typed string
			live := portsmocks.NewMockLiveText(t)
			typingInto(t, live, &typed)
			// The tainted final is the only Set: no erase after taint.
			live.EXPECT().Set(mock.Anything, "final").Return(errors.New("tainted")).Once()
			live.EXPECT().Close().Return(nil).Once()
			f.s.Live = newLiveSink(t, live, nil)
			f.rec.EXPECT().PCM().Return(strings.NewReader(""))
			f.rec.EXPECT().Stop().Return(f.audio(), nil)
			f.s.Streamer = newStreamer(t, func(_ context.Context, r io.Reader, _ string, _ func(string)) (string, error) {
				_, _ = io.ReadAll(r)
				return "final", nil
			})
			cmds := toggled()
			f.fb.EXPECT().Insert(mock.Anything, "final").RunAndReturn(func(ctx context.Context, _ string) error {
				time.Sleep(100 * time.Millisecond) // asserted in StopToFinal
				cmds <- domain.Press{Cmd: domain.CommandCancel}
				if blocking {
					<-ctx.Done()
					return ctx.Err()
				}
				synctest.Wait() // the cancel is pending when the fallback succeeds
				return nil
			})
			require.ErrorIs(t, f.s.Run(context.Background(), cmds), domain.ErrCanceled)
			// A successful fallback counts as delivered even if canceled after.
			stats := Stats{StopToFinal: 100 * time.Millisecond, Source: "stream", FinalRunes: 5, FinalInsertRunes: 5}
			if blocking {
				stats.StopToFinal = 0
			}
			require.Equal(t, stats, f.s.Stats())
		})
	}
}
