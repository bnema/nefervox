package core

import (
	"context"
	"io"
	"sync/atomic"
	"testing"

	"github.com/stretchr/testify/mock"

	"bnema.dev/nefervox/internal/domain"
	portsmocks "bnema.dev/nefervox/internal/mocks/ports"
	"bnema.dev/nefervox/internal/ports"
)

// liveRecord is the state behind a MockLiveText: every Set call, the text the
// successful Sets produced, and whether Close ran.
type liveRecord struct {
	t        *testing.T
	typed    string
	calls    []string
	ctxErrs  []error
	hook     func(context.Context, string) error
	active   atomic.Bool
	closed   bool
	closeErr error
}

// set records the call, runs the optional hook, then honours ctx like a real
// keyboard: a done ctx always fails the Set.
func (r *liveRecord) set(ctx context.Context, text string) error {
	if !r.active.CompareAndSwap(false, true) {
		r.t.Error("concurrent Set")
	}
	defer r.active.Store(false)
	r.calls = append(r.calls, text)
	r.ctxErrs = append(r.ctxErrs, ctx.Err())
	if r.hook != nil {
		if err := r.hook(ctx, text); err != nil {
			return err
		}
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	backspaces, insert := domain.Edit(r.typed, text)
	runes := []rune(r.typed)
	r.typed = string(runes[:len(runes)-backspaces]) + insert
	return nil
}

func (r *liveRecord) close() error {
	r.closed = true
	return r.closeErr
}

// newLiveText returns a MockLiveText backed by r. Close must run exactly once.
func newLiveText(t *testing.T, r *liveRecord) *portsmocks.MockLiveText {
	r.t = t
	m := portsmocks.NewMockLiveText(t)
	m.EXPECT().Set(mock.Anything, mock.Anything).RunAndReturn(r.set).Maybe()
	m.EXPECT().Typed().RunAndReturn(func() string { return r.typed }).Maybe()
	m.EXPECT().Close().RunAndReturn(r.close).Once()
	return m
}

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

// focusRecord is the state behind a MockFocusWatch: the channel the test
// closes, the ctx Watch received, and whether Close ran.
type focusRecord struct {
	changed chan struct{}
	ctx     context.Context
	closed  bool
}

// newFocus returns a MockFocusWatcher whose single Watch yields a
// MockFocusWatch backed by r.
func newFocus(t *testing.T, r *focusRecord) *portsmocks.MockFocusWatcher {
	r.changed = make(chan struct{})
	watch := portsmocks.NewMockFocusWatch(t)
	watch.EXPECT().Changed().Return(r.changed).Maybe()
	watch.EXPECT().Close().RunAndReturn(func() error { r.closed = true; return nil }).Once()
	m := portsmocks.NewMockFocusWatcher(t)
	m.EXPECT().Watch(mock.Anything).RunAndReturn(func(ctx context.Context) (ports.FocusWatch, error) {
		r.ctx = ctx
		return watch, nil
	}).Once()
	return m
}
