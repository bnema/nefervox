package core

import (
	"context"
	"io"
	"sync/atomic"
	"testing"

	"github.com/stretchr/testify/mock"

	portsmocks "bnema.dev/nefervox/internal/mocks/ports"
	"bnema.dev/nefervox/internal/ports"
)

// newLiveSink returns a MockLiveSink opened once, yielding text or err.
func newLiveSink(t *testing.T, text ports.LiveText, err error) *portsmocks.MockLiveSink {
	m := portsmocks.NewMockLiveSink(t)
	m.EXPECT().Open(mock.Anything).Return(text, err).Once()
	return m
}

// newStreamer returns a MockStreamTranscriber whose single Stream runs fn.
func newStreamer(t *testing.T, fn func(context.Context, io.Reader, string, func(string)) (string, error)) *portsmocks.MockStreamTranscriber {
	m := portsmocks.NewMockStreamTranscriber(t)
	m.EXPECT().Stream(mock.Anything, mock.Anything, mock.Anything, mock.Anything).RunAndReturn(fn).Once()
	return m
}

// typingInto wires m.Typed to *typed and returns a Set body that behaves like
// a keyboard: it fails on a done ctx, otherwise records text as typed.
// It reports overlapping Sets, which the live typer must serialize.
func typingInto(t *testing.T, m *portsmocks.MockLiveText, typed *string) func(context.Context, string) error {
	var active atomic.Bool
	m.EXPECT().Typed().RunAndReturn(func() string { return *typed }).Maybe()
	return func(ctx context.Context, text string) error {
		if !active.CompareAndSwap(false, true) {
			t.Error("concurrent Set")
		}
		defer active.Store(false)
		if err := ctx.Err(); err != nil {
			return err
		}
		*typed = text
		return nil
	}
}

// forbidSet allows Set(text) without failing on the typer goroutine and
// returns a flag the test asserts false once Run has returned.
func forbidSet(m *portsmocks.MockLiveText, text string) *bool {
	var called bool
	m.EXPECT().Set(mock.Anything, text).RunAndReturn(func(context.Context, string) error {
		called = true
		return nil
	}).Maybe()
	return &called
}

// blockUntilDone is a Set that only returns once its ctx ends.
func blockUntilDone(ctx context.Context, _ string) error {
	<-ctx.Done()
	return ctx.Err()
}

// newFocus returns a MockFocusWatcher whose single Watch stores its ctx in
// *watchCtx and yields a MockFocusWatch signalling on changed, closed once.
func newFocus(t *testing.T, changed <-chan struct{}, watchCtx *context.Context) *portsmocks.MockFocusWatcher {
	watch := portsmocks.NewMockFocusWatch(t)
	watch.EXPECT().Changed().Return(changed).Maybe() // constant accessor
	watch.EXPECT().Close().Return(nil).Once()
	m := portsmocks.NewMockFocusWatcher(t)
	m.EXPECT().Watch(mock.Anything).RunAndReturn(func(ctx context.Context) (ports.FocusWatch, error) {
		*watchCtx = ctx
		return watch, nil
	}).Once()
	return m
}
