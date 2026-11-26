package core

import (
	"context"
	"errors"
	"fmt"
	"io"
	"strings"
	"testing"
	"testing/synctest"

	"bnema.dev/nefervox/internal/domain"
	portsmocks "bnema.dev/nefervox/internal/mocks/ports"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"
)

func TestFocusChangeStopsTyping(t *testing.T) {
	for _, phase := range []string{"interim", "final", "cancel"} {
		t.Run(phase, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				f := newFixture(t)
				changed := make(chan struct{})
				var watchCtx context.Context
				f.s.Focus = newFocus(t, changed, &watchCtx)
				var typed string
				live := portsmocks.NewMockLiveText(t)
				apply := typingInto(t, live, &typed)
				loseFocus := func(ctx context.Context, s string) error {
					close(changed)
					return blockUntilDone(ctx, s)
				}
				if phase == "final" {
					live.EXPECT().Set(mock.Anything, "partial").RunAndReturn(apply).Once()
					live.EXPECT().Set(mock.Anything, "final").RunAndReturn(loseFocus).Once()
				} else {
					// Focus lost mid-interim: no final Set and no erase.
					live.EXPECT().Set(mock.Anything, "partial").RunAndReturn(loseFocus).Once()
				}
				finalTyped := new(bool)
				if phase != "final" {
					finalTyped = forbidSet(live, "final")
				}
				erased := forbidSet(live, "")
				live.EXPECT().Close().Return(nil).Once()
				f.s.Live = newLiveSink(t, live, nil)
				reader, writer := io.Pipe()
				defer func() { _ = reader.Close() }() // io.Pipe Close never fails
				defer func() { _ = writer.Close() }()
				f.rec.EXPECT().PCM().Return(reader)
				cmds := make(chan domain.Command, 1)
				if phase == "cancel" {
					f.rec.EXPECT().Cancel().Run(func() { _ = writer.Close() })
				} else {
					f.rec.EXPECT().Stop().Run(func() { _ = writer.Close() }).Return(f.audio(), nil)
					f.fb.EXPECT().Insert(mock.Anything, "final").Return(nil)
				}
				f.s.Streamer = newStreamer(t, func(_ context.Context, r io.Reader, _ string, u func(string)) (string, error) {
					u("partial")
					_, _ = io.ReadAll(r)
					return "final", nil
				})
				go func() {
					synctest.Wait()
					if phase == "cancel" {
						cmds <- domain.CommandCancel
					} else {
						cmds <- domain.CommandToggle
					}
				}()
				err := f.s.Run(context.Background(), cmds)
				require.False(t, *finalTyped, "no final Set after a focus change")
				require.False(t, *erased, "no erase after a focus change")
				if phase == "cancel" {
					require.ErrorIs(t, err, domain.ErrCanceled)
					require.NotContains(t, err.Error(), "erase dictated text", "a focus change skips the erase")
				} else {
					require.ErrorContains(t, err, "focus changed, text copied to clipboard")
				}
				if phase == "final" {
					require.Equal(t, "partial", typed)
				} else {
					require.Equal(t, "", typed)
				}
				require.ErrorIs(t, watchCtx.Err(), context.Canceled)
			})
		})
	}
}

func TestFocusWatchFailureFinalOnly(t *testing.T) {
	for _, closeErr := range []error{nil, errors.New("close failed")} {
		t.Run(fmt.Sprint(closeErr), func(t *testing.T) { focusWatchFailureFinalOnly(t, closeErr) })
	}
}

func focusWatchFailureFinalOnly(t *testing.T, closeErr error) {
	synctest.Test(t, func(t *testing.T) {
		f := newFixture(t)
		live := portsmocks.NewMockLiveText(t) // no Set: final-only
		live.EXPECT().Close().Return(closeErr).Once()
		f.s.Live = newLiveSink(t, live, nil)
		watcher := portsmocks.NewMockFocusWatcher(t)
		watcher.EXPECT().Watch(mock.Anything).Return(nil, errors.New("unsupported")).Once()
		f.s.Focus = watcher
		f.rec.EXPECT().PCM().Return(strings.NewReader(""))
		f.rec.EXPECT().Stop().Return(f.audio(), nil)
		f.s.Streamer = newStreamer(t, func(_ context.Context, r io.Reader, _ string, u func(string)) (string, error) {
			u("ignored")
			_, _ = io.ReadAll(r)
			return "final", nil
		})
		f.sink.EXPECT().Insert(mock.Anything, "final").Return(nil)
		err := f.s.Run(context.Background(), toggled())
		if closeErr == nil {
			require.NoError(t, err)
		} else {
			require.ErrorIs(t, err, closeErr)
		}
	})
}

func TestFocusWatchClosedOnStopError(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newFixture(t)
		var watchCtx context.Context
		live := portsmocks.NewMockLiveText(t)
		live.EXPECT().Close().Return(nil).Once()
		f.s.Live = newLiveSink(t, live, nil)
		f.s.Focus = newFocus(t, make(chan struct{}), &watchCtx)
		f.s.Streamer = newStreamer(t, func(ctx context.Context, _ io.Reader, _ string, _ func(string)) (string, error) {
			<-ctx.Done()
			return "", ctx.Err()
		})
		f.rec.EXPECT().PCM().Return(strings.NewReader(""))
		sentinel := errors.New("stop failed")
		f.rec.EXPECT().Stop().Return(domain.Audio{}, sentinel)
		require.ErrorIs(t, f.s.Run(context.Background(), toggled()), sentinel)
		require.ErrorIs(t, watchCtx.Err(), context.Canceled)
	})
}

func TestFocusSurvivesStreamFallback(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newFixture(t)
		changed := make(chan struct{})
		var watchCtx context.Context
		f.s.Focus = newFocus(t, changed, &watchCtx)
		var typed string
		watchErr := errNotCalled
		live := portsmocks.NewMockLiveText(t)
		typingInto(t, live, &typed)
		live.EXPECT().Set(mock.Anything, "full final").RunAndReturn(func(ctx context.Context, s string) error {
			watchErr = watchCtx.Err()
			close(changed)
			return blockUntilDone(ctx, s)
		}).Once()
		live.EXPECT().Close().Return(nil).Once()
		f.s.Live = newLiveSink(t, live, nil)
		f.rec.EXPECT().PCM().Return(strings.NewReader(""))
		f.rec.EXPECT().Stop().Return(f.audio(), nil)
		f.s.Streamer = newStreamer(t, func(context.Context, io.Reader, string, func(string)) (string, error) {
			return "", errors.New("stream failed")
		})
		f.stt.EXPECT().Transcribe(mock.Anything, f.audio(), "").Return("full final", nil)
		f.fb.EXPECT().Insert(mock.Anything, "full final").Return(nil)
		require.ErrorContains(t, f.s.Run(context.Background(), toggled()), "focus changed, text copied to clipboard")
		require.NoError(t, watchErr, "focus watch must outlive the stream fallback")
		require.ErrorIs(t, watchCtx.Err(), context.Canceled)
	})
}

func TestFocusChangeInterruptsCleanupErase(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newFixture(t)
		changed := make(chan struct{})
		var watchCtx context.Context
		f.s.Focus = newFocus(t, changed, &watchCtx)
		var typed string
		watchErr, eraseCtxErr := errNotCalled, errNotCalled
		live := portsmocks.NewMockLiveText(t)
		typingInto(t, live, &typed)
		live.EXPECT().Set(mock.Anything, "").RunAndReturn(func(ctx context.Context, s string) error {
			watchErr, eraseCtxErr = watchCtx.Err(), ctx.Err()
			close(changed)
			return blockUntilDone(ctx, s)
		}).Once()
		live.EXPECT().Close().Return(nil).Once()
		f.s.Live = newLiveSink(t, live, nil)
		f.rec.EXPECT().PCM().Return(strings.NewReader(""))
		f.rec.EXPECT().Cancel().Return()
		f.s.Streamer = newStreamer(t, func(ctx context.Context, _ io.Reader, _ string, _ func(string)) (string, error) {
			<-ctx.Done()
			return "", ctx.Err()
		})
		cmds := make(chan domain.Command, 1)
		cmds <- domain.CommandCancel
		err := f.s.Run(context.Background(), cmds)
		require.NoError(t, eraseCtxErr, "erase must start with a live context")
		require.NoError(t, watchErr, "focus watch must outlive the erase start")
		require.ErrorIs(t, err, domain.ErrCanceled)
		require.ErrorContains(t, err, "erase dictated text:")
	})
}
