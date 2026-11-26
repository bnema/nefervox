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
				watch := &focusRecord{}
				live := &liveRecord{}
				f.s.Live = newLiveSink(t, newLiveText(t, live), nil)
				f.s.Focus = newFocus(t, watch)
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
				live.hook = func(ctx context.Context, text string) error {
					if (phase == "final" && text == "final") || (phase != "final" && text == "partial") {
						close(watch.changed)
						<-ctx.Done()
						return ctx.Err()
					}
					return nil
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
				if phase == "cancel" {
					require.ErrorIs(t, err, domain.ErrCanceled)
				} else {
					require.ErrorContains(t, err, "focus changed, text copied to clipboard")
				}
				if phase == "final" {
					require.Equal(t, []string{"partial", "final"}, live.calls)
				} else {
					require.Equal(t, []string{"partial"}, live.calls)
				}
				require.True(t, watch.closed)
				require.True(t, live.closed)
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
		live := &liveRecord{closeErr: closeErr}
		f.s.Live = newLiveSink(t, newLiveText(t, live), nil)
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
		require.Empty(t, live.calls)
		require.True(t, live.closed)
	})
}

func TestFocusWatchClosedOnStopError(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newFixture(t)
		live := &liveRecord{}
		watch := &focusRecord{}
		f.s.Live = newLiveSink(t, newLiveText(t, live), nil)
		f.s.Focus = newFocus(t, watch)
		f.s.Streamer = newStreamer(t, func(ctx context.Context, _ io.Reader, _ string, _ func(string)) (string, error) {
			<-ctx.Done()
			return "", ctx.Err()
		})
		f.rec.EXPECT().PCM().Return(strings.NewReader(""))
		sentinel := errors.New("stop failed")
		f.rec.EXPECT().Stop().Return(domain.Audio{}, sentinel)
		require.ErrorIs(t, f.s.Run(context.Background(), toggled()), sentinel)
		require.True(t, watch.closed)
		require.True(t, live.closed)
	})
}

func TestFocusSurvivesStreamFallback(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newFixture(t)
		watch := &focusRecord{}
		live := &liveRecord{}
		f.s.Live = newLiveSink(t, newLiveText(t, live), nil)
		f.s.Focus = newFocus(t, watch)
		f.rec.EXPECT().PCM().Return(strings.NewReader(""))
		f.rec.EXPECT().Stop().Return(f.audio(), nil)
		f.s.Streamer = newStreamer(t, func(context.Context, io.Reader, string, func(string)) (string, error) {
			return "", errors.New("stream failed")
		})
		f.stt.EXPECT().Transcribe(mock.Anything, f.audio(), "").Return("full final", nil)
		var watchErrs []error
		live.hook = func(ctx context.Context, _ string) error {
			watchErrs = append(watchErrs, watch.ctx.Err())
			close(watch.changed)
			<-ctx.Done()
			return ctx.Err()
		}
		f.fb.EXPECT().Insert(mock.Anything, "full final").Return(nil)
		require.ErrorContains(t, f.s.Run(context.Background(), toggled()), "focus changed, text copied to clipboard")
		require.Equal(t, []string{"full final"}, live.calls)
		require.Equal(t, []error{nil}, watchErrs, "focus watch must outlive the stream fallback")
		require.True(t, watch.closed)
		require.ErrorIs(t, watch.ctx.Err(), context.Canceled)
	})
}

func TestFocusChangeInterruptsCleanupErase(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newFixture(t)
		watch := &focusRecord{}
		live := &liveRecord{}
		f.s.Live = newLiveSink(t, newLiveText(t, live), nil)
		f.s.Focus = newFocus(t, watch)
		f.rec.EXPECT().PCM().Return(strings.NewReader(""))
		f.rec.EXPECT().Cancel().Return()
		f.s.Streamer = newStreamer(t, func(ctx context.Context, _ io.Reader, _ string, _ func(string)) (string, error) {
			<-ctx.Done()
			return "", ctx.Err()
		})
		var watchErrs []error
		live.hook = func(ctx context.Context, _ string) error {
			watchErrs = append(watchErrs, watch.ctx.Err())
			close(watch.changed)
			<-ctx.Done()
			return ctx.Err()
		}
		cmds := make(chan domain.Command, 1)
		cmds <- domain.CommandCancel
		err := f.s.Run(context.Background(), cmds)
		require.ErrorIs(t, err, domain.ErrCanceled)
		require.ErrorContains(t, err, "erase dictated text:")
		require.Equal(t, []string{""}, live.calls)
		require.Equal(t, []error{nil}, watchErrs, "focus watch must outlive the erase start")
		require.NoError(t, live.ctxErrs[0], "erase must start with a live context")
		require.True(t, watch.closed)
		require.True(t, live.closed)
	})
}
