package core

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"time"

	"bnema.dev/nefervox/internal/domain"
	"bnema.dev/nefervox/internal/ports"
)

type liveRequest struct {
	ctx    context.Context
	text   string
	finish bool
	erase  bool
	reply  chan error
}

// liveTyper serializes every LiveText operation. Updates replace a one-slot
// mailbox rather than queuing work behind a slow keyboard.
type liveTyper struct {
	mu       sync.Mutex
	latest   string
	wake     chan struct{}
	requests chan liveRequest
	cancel   context.CancelFunc
	done     chan struct{}
}

func newLiveTyper(parent context.Context, text ports.LiveText) *liveTyper {
	ctx, cancel := context.WithCancel(parent)
	l := &liveTyper{wake: make(chan struct{}, 1), requests: make(chan liveRequest), cancel: cancel, done: make(chan struct{})}
	go func() {
		defer close(l.done)
		var taint error
		set := func(ctx context.Context, target string) error {
			if taint != nil {
				return taint
			}
			err := text.Set(ctx, target)
			if err != nil && !(ctx.Err() != nil && (errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded))) {
				taint = err
			}
			return err
		}
		updates := l.wake
		for {
			select {
			case <-updates:
				if ctx.Err() != nil {
					updates = nil
					continue
				}
				l.mu.Lock()
				target := domain.Normalize(l.latest)
				l.mu.Unlock()
				if n, _ := domain.Edit(text.Typed(), target); n <= 32 && taint == nil {
					_ = set(ctx, target)
				}
			case r := <-l.requests:
				if r.finish {
					var err error
					if r.erase && taint == nil {
						if e := set(r.ctx, ""); e != nil {
							err = fmt.Errorf("erase dictated text: %w", e)
						}
					}
					r.reply <- errors.Join(err, text.Close())
					return
				}
				// A final supersedes every queued interim.
				updates = nil
				r.reply <- set(r.ctx, r.text)
			}
		}
	}()
	return l
}

func (l *liveTyper) update(text string) {
	l.mu.Lock()
	l.latest = text
	l.mu.Unlock()
	select {
	case l.wake <- struct{}{}:
	default:
	}
}

func (l *liveTyper) final(ctx context.Context, text string) error {
	l.cancel()
	reply := make(chan error, 1)
	l.requests <- liveRequest{ctx: ctx, text: text, reply: reply}
	return <-reply
}

func (l *liveTyper) close(parent context.Context, erase bool) error {
	l.cancel() // interrupt and serialize behind any running Set
	ctx, cancel := context.WithTimeout(context.WithoutCancel(parent), 5*time.Second)
	defer cancel()
	stop := context.AfterFunc(parent, cancel)
	defer stop()
	if parent.Err() != nil {
		cancel()
	}
	reply := make(chan error, 1)
	l.requests <- liveRequest{ctx: ctx, finish: true, erase: erase && parent.Err() == nil, reply: reply}
	err := <-reply
	<-l.done
	return err
}
