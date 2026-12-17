package highlight

import (
	"context"
	"sync"
	"time"

	"bnema.dev/nefervox/internal/domain"
	"bnema.dev/nefervox/internal/ports"
)

// Surface draws one highlight at a time. *Highlighter implements it.
type Surface interface {
	Show(ctx context.Context, h domain.Highlight) error
	Clear() error
	Close() error
}

// Lazy is the highlighter commands share. It starts its Surface on the first
// Show, so a command that never highlights opens no Wayland connection, and
// it removes a kept highlight after its linger.
type Lazy struct {
	start func() Surface
	// ops serializes Show, Clear and the delayed removal on the Surface, so
	// a removal that passed its generation check cannot clear a newer
	// highlight. A one-slot channel, not a mutex: Close must not wait for
	// it, and tests see a blocked send as durably blocked.
	ops chan struct{}

	mu      sync.Mutex
	s       Surface
	showing bool
	idle    chan struct{} // closed while nothing is shown
	timer   *time.Timer
	gen     uint64 // invalidates a pending removal
}

var _ ports.Highlighter = (*Lazy)(nil)

// NewLazy draws on display ("" selects $WAYLAND_DISPLAY).
func NewLazy(display string) *Lazy {
	return newLazy(func() Surface { return Start(display) })
}

func newLazy(start func() Surface) *Lazy {
	idle := make(chan struct{})
	close(idle)
	return &Lazy{start: start, ops: make(chan struct{}, 1), idle: idle}
}

func (l *Lazy) Show(ctx context.Context, h domain.Highlight) error {
	select {
	case l.ops <- struct{}{}:
	case <-ctx.Done():
		return ctx.Err()
	}
	defer func() { <-l.ops }()
	l.mu.Lock()
	l.cancelLocked()
	if l.s == nil {
		l.s = l.start()
	}
	s := l.s
	l.mu.Unlock()
	if err := s.Show(ctx, h); err != nil {
		return err
	}
	l.mu.Lock()
	if !l.showing {
		l.showing, l.idle = true, make(chan struct{})
	}
	l.mu.Unlock()
	return nil
}

func (l *Lazy) Clear() error {
	l.ops <- struct{}{}
	defer func() { <-l.ops }()
	l.mu.Lock()
	l.cancelLocked()
	l.hiddenLocked()
	s := l.s
	l.mu.Unlock()
	if s == nil {
		return nil
	}
	return s.Clear()
}

// ClearAfter removes the shown highlight after d. A later Show, Clear or
// Close cancels it.
func (l *Lazy) ClearAfter(d time.Duration) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.cancelLocked()
	if !l.showing {
		return
	}
	gen := l.gen
	l.timer = time.AfterFunc(d, func() {
		l.ops <- struct{}{}
		defer func() { <-l.ops }()
		l.mu.Lock()
		if l.gen != gen {
			l.mu.Unlock()
			return
		}
		l.timer = nil
		l.hiddenLocked()
		s := l.s
		l.mu.Unlock()
		_ = s.Clear() // a failed removal shows on the next Show
	})
}

// Wait returns once nothing is shown, or when ctx ends.
func (l *Lazy) Wait(ctx context.Context) error {
	l.mu.Lock()
	idle := l.idle
	l.mu.Unlock()
	select {
	case <-idle:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// Close removes any highlight and stops the Surface.
func (l *Lazy) Close() error {
	l.mu.Lock()
	l.cancelLocked()
	l.hiddenLocked()
	s := l.s
	l.mu.Unlock()
	if s == nil {
		return nil
	}
	return s.Close()
}

func (l *Lazy) cancelLocked() {
	l.gen++
	if l.timer != nil {
		l.timer.Stop()
		l.timer = nil
	}
}

func (l *Lazy) hiddenLocked() {
	if l.showing {
		l.showing = false
		close(l.idle)
	}
}
