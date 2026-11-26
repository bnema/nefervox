package core

import (
	"context"
	"errors"
	"io"
	"strings"
	"testing"
	"testing/synctest"

	"bnema.dev/nefervox/internal/domain"
	"bnema.dev/nefervox/internal/ports"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"
)

type fakeFocus struct {
	changed chan struct{}
	closed  bool
}

func (f *fakeFocus) Changed() <-chan struct{} { return f.changed }
func (f *fakeFocus) Close() error             { f.closed = true; return nil }

type focusFunc func(context.Context) (ports.FocusWatch, error)

func (f focusFunc) Watch(ctx context.Context) (ports.FocusWatch, error) { return f(ctx) }

func TestFocusChangeStopsTyping(t *testing.T) {
	for _, phase := range []string{"interim", "final", "cancel"} {
		t.Run(phase, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				f := newFixture(t)
				watch := &fakeFocus{changed: make(chan struct{})}
				live := &fakeLive{t: t}
				f.s.Live = liveSinkFunc(func(context.Context) (ports.LiveText, error) { return live, nil })
				f.s.Focus = focusFunc(func(context.Context) (ports.FocusWatch, error) { return watch, nil })
				reader, writer := io.Pipe()
				defer reader.Close()
				defer writer.Close()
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
				f.s.Streamer = streamFunc(func(_ context.Context, r io.Reader, _ string, u func(string)) (string, error) {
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
	f := newFixture(t)
	live := &fakeLive{t: t}
	f.s.Live = liveSinkFunc(func(context.Context) (ports.LiveText, error) { return live, nil })
	f.s.Focus = focusFunc(func(context.Context) (ports.FocusWatch, error) { return nil, errors.New("unsupported") })
	f.rec.EXPECT().PCM().Return(strings.NewReader(""))
	f.rec.EXPECT().Stop().Return(f.audio(), nil)
	f.s.Streamer = streamFunc(func(_ context.Context, r io.Reader, _ string, u func(string)) (string, error) {
		u("ignored")
		_, _ = io.ReadAll(r)
		return "final", nil
	})
	f.sink.EXPECT().Insert(mock.Anything, "final").Return(nil)
	require.NoError(t, f.s.Run(context.Background(), toggled()))
	require.Empty(t, live.calls)
	require.True(t, live.closed)
}

func TestFocusWatchClosedOnStopError(t *testing.T) {
	f := newFixture(t)
	live := &fakeLive{t: t}
	watch := &fakeFocus{changed: make(chan struct{})}
	f.s.Live = liveSinkFunc(func(context.Context) (ports.LiveText, error) { return live, nil })
	f.s.Focus = focusFunc(func(context.Context) (ports.FocusWatch, error) { return watch, nil })
	f.s.Streamer = streamFunc(func(ctx context.Context, _ io.Reader, _ string, _ func(string)) (string, error) {
		<-ctx.Done()
		return "", ctx.Err()
	})
	f.rec.EXPECT().PCM().Return(strings.NewReader(""))
	sentinel := errors.New("stop failed")
	f.rec.EXPECT().Stop().Return(domain.Audio{}, sentinel)
	require.ErrorIs(t, f.s.Run(context.Background(), toggled()), sentinel)
	require.True(t, watch.closed)
	require.True(t, live.closed)
}

func TestFocusSurvivesStreamFallback(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newFixture(t)
		watch := &fakeFocus{changed: make(chan struct{})}
		var watchCtx context.Context
		live := &fakeLive{t: t}
		f.s.Live = liveSinkFunc(func(context.Context) (ports.LiveText, error) { return live, nil })
		f.s.Focus = focusFunc(func(ctx context.Context) (ports.FocusWatch, error) { watchCtx = ctx; return watch, nil })
		f.rec.EXPECT().PCM().Return(strings.NewReader(""))
		f.rec.EXPECT().Stop().Return(f.audio(), nil)
		f.s.Streamer = streamFunc(func(context.Context, io.Reader, string, func(string)) (string, error) {
			return "", errors.New("stream failed")
		})
		f.stt.EXPECT().Transcribe(mock.Anything, f.audio(), "").Return("full final", nil)
		live.hook = func(ctx context.Context, text string) error {
			require.NoError(t, watchCtx.Err())
			close(watch.changed)
			<-ctx.Done()
			return ctx.Err()
		}
		f.fb.EXPECT().Insert(mock.Anything, "full final").Return(nil)
		require.ErrorContains(t, f.s.Run(context.Background(), toggled()), "focus changed, text copied to clipboard")
		require.Equal(t, []string{"full final"}, live.calls)
		require.True(t, watch.closed)
		require.ErrorIs(t, watchCtx.Err(), context.Canceled)
	})
}

func TestFocusChangeInterruptsCleanupErase(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newFixture(t)
		watch := &fakeFocus{changed: make(chan struct{})}
		var watchCtx context.Context
		live := &fakeLive{t: t}
		f.s.Live = liveSinkFunc(func(context.Context) (ports.LiveText, error) { return live, nil })
		f.s.Focus = focusFunc(func(ctx context.Context) (ports.FocusWatch, error) { watchCtx = ctx; return watch, nil })
		f.rec.EXPECT().PCM().Return(strings.NewReader(""))
		f.rec.EXPECT().Cancel().Return()
		f.s.Streamer = streamFunc(func(ctx context.Context, _ io.Reader, _ string, _ func(string)) (string, error) {
			<-ctx.Done()
			return "", ctx.Err()
		})
		live.hook = func(ctx context.Context, text string) error {
			require.Equal(t, "", text)
			require.NoError(t, watchCtx.Err())
			require.NoError(t, ctx.Err())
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
		require.True(t, watch.closed)
		require.True(t, live.closed)
	})
}
