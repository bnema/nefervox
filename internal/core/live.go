package core

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode/utf8"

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
	mu           sync.Mutex
	latest       string
	wake         chan struct{}
	requests     chan liveRequest
	cancel       context.CancelFunc
	done         chan struct{}
	focused      context.Context
	loseFocus    context.CancelFunc
	focusChanged atomic.Bool
	changed      <-chan struct{}
	// Guarded by mu; counts only, never text.
	firstText time.Time
	stats     liveStats
}

// liveStats counts the live edits of one dictation.
type liveStats struct {
	skipped, maxBackspaces, interimBackspaces                                   int
	typedRunes, finalRunes, prefixRunes, suffixRunes, finalBackspaces, inserted int
}

// commonSuffix counts the runes a and b share at their end.
func commonSuffix(a, b []rune) int {
	n := 0
	for n < len(a) && n < len(b) && a[len(a)-1-n] == b[len(b)-1-n] {
		n++
	}
	return n
}

func newLiveTyper(parent context.Context, text ports.LiveText, delay time.Duration) *liveTyper {
	ctx, cancel := context.WithCancel(parent)
	focused, loseFocus := context.WithCancel(parent)
	l := &liveTyper{wake: make(chan struct{}, 1), requests: make(chan liveRequest), cancel: cancel, done: make(chan struct{}), focused: focused, loseFocus: loseFocus}
	go func() {
		defer close(l.done)
		var taint error
		set := func(ctx context.Context, target string) error {
			l.mu.Lock()
			changed := l.changed
			l.mu.Unlock()
			select {
			case <-changed:
				l.focusLost()
			default:
			}
			if l.focusChanged.Load() {
				return errFocusChanged
			}
			if taint != nil {
				return taint
			}
			setCtx, stopSet := context.WithCancel(ctx)
			stopFocus := context.AfterFunc(l.focused, stopSet)
			if l.focused.Err() != nil {
				stopSet()
			}
			err := text.Set(setCtx, target)
			stopFocus()
			stopSet()
			if l.focusChanged.Load() {
				return errFocusChanged
			}
			if err != nil && (ctx.Err() == nil || (!errors.Is(err, context.Canceled) && !errors.Is(err, context.DeadlineExceeded))) {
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
				// set refuses after a taint; the cap keeps interim corrections short.
				n, _ := domain.Edit(text.Typed(), target)
				l.mu.Lock()
				l.stats.maxBackspaces = max(l.stats.maxBackspaces, n)
				if n > 32 {
					l.stats.skipped++
				}
				l.mu.Unlock()
				if n <= 32 && set(ctx, target) == nil {
					l.mu.Lock()
					l.stats.interimBackspaces += n
					l.mu.Unlock()
				}
			case r := <-l.requests:
				if r.finish {
					var err error
					if r.erase && taint == nil && !l.focusChanged.Load() {
						ectx, cancel := context.WithTimeout(r.ctx, eraseTimeout(text.Typed(), delay))
						if e := set(ectx, ""); e != nil {
							err = fmt.Errorf("erase dictated text: %w", e)
						}
						cancel()
					}
					r.reply <- errors.Join(err, text.Close())
					return
				}
				// A final supersedes every queued interim.
				updates = nil
				typed := text.Typed()
				n, insert := domain.Edit(typed, r.text)
				l.mu.Lock()
				l.stats.typedRunes = utf8.RuneCountInString(typed)
				l.stats.finalRunes = utf8.RuneCountInString(r.text)
				l.stats.prefixRunes = l.stats.typedRunes - n
				// After the prefix, so prefix+suffix never exceeds either length.
				l.stats.suffixRunes = commonSuffix([]rune(typed)[l.stats.prefixRunes:], []rune(insert))
				l.stats.finalBackspaces = n
				l.stats.inserted = utf8.RuneCountInString(insert)
				l.mu.Unlock()
				r.reply <- set(r.ctx, r.text)
			}
		}
	}()
	return l
}

func (l *liveTyper) update(text string) {
	l.mu.Lock()
	l.latest = text
	if l.firstText.IsZero() && strings.TrimSpace(text) != "" {
		l.firstText = time.Now()
	}
	l.mu.Unlock()
	select {
	case l.wake <- struct{}{}:
	default:
	}
}

// counts returns the edit counts and when the first non-empty interim arrived.
func (l *liveTyper) counts() (liveStats, time.Time) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.stats, l.firstText
}

func (l *liveTyper) final(ctx context.Context, text string) error {
	l.cancel()
	reply := make(chan error, 1)
	l.requests <- liveRequest{ctx: ctx, text: text, reply: reply}
	return <-reply
}

func (l *liveTyper) close(parent context.Context, erase bool) error {
	defer l.loseFocus()
	l.cancel() // interrupt and serialize behind any running Set
	// Only the erase is bounded (eraseTimeout); Close itself is not.
	ctx, cancel := context.WithCancel(context.WithoutCancel(parent))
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

// eraseTimeout bounds a cancel's erase: 5s plus, per typed rune, the per-key
// delay and 10ms for flush roundtrips.
func eraseTimeout(typed string, delay time.Duration) time.Duration {
	return 5*time.Second + time.Duration(utf8.RuneCountInString(typed))*(delay+10*time.Millisecond)
}

var errFocusChanged = errors.New("focus changed")

func (l *liveTyper) focusLost() {
	l.focusChanged.Store(true)
	l.loseFocus()
	l.cancel()
}
