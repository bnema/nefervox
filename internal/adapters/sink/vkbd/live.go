package vkbd

import (
	"context"
	"errors"
	"time"

	"bnema.dev/nefervox/internal/domain"
	"bnema.dev/nefervox/internal/ports"
)

var _ ports.LiveSink = Sink{}

// Open starts a single-owner dictation. Set, Typed and Close must not overlap;
// Typed may be called after Set returns, including after an error. A failed Set
// invalidates this dictation: only Typed and Close may be used afterward.
func (s Sink) Open(ctx context.Context) (ports.LiveText, error) {
	session, err := openSession(ctx)
	if err != nil {
		return nil, err
	}
	return &liveText{session: session, delay: s.Delay}, nil
}

type liveText struct {
	session  *session
	delay    time.Duration
	typed    []rune
	failed   error
	closed   bool
	closeErr error
}

func (l *liveText) Typed() string { return string(l.typed) }
func (l *liveText) Close() error {
	if !l.closed {
		l.closed = true
		l.closeErr = l.session.close()
	}
	return l.closeErr
}

func (l *liveText) Set(ctx context.Context, text string) (err error) {
	if l.closed {
		return errors.New("live keyboard closed")
	}
	if l.failed != nil {
		return l.failed
	}
	// Planning advances the session's keymap state. As with session bursts,
	// any failure requires Close rather than retrying a partially sent map.
	defer func() {
		if err != nil {
			l.failed = err
		}
	}()
	backspaces, insert := domain.Edit(l.Typed(), string(normalizeText(text)))
	if backspaces == 0 && insert == "" {
		return ctx.Err()
	}
	chunks := l.session.mapping.plan([]rune(insert))
	if backspaces > 0 {
		c := chunk{keys: make([]uint32, backspaces)}
		for i := range c.keys {
			c.keys[i] = backspaceCode
		}
		if len(chunks) == 0 && !l.session.mapping.uploaded {
			c.keymap = keymap(l.session.mapping.order)
			l.session.mapping.uploaded = true
		}
		chunks = append([]chunk{c}, chunks...)
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	out := l.session.out
	if err := out.modifiers(); err != nil {
		return err
	}
	sent := 0
	for _, c := range chunks {
		if c.keymap != "" {
			if err := out.keymap(c.keymap); err != nil {
				return err
			}
		}
		for i, code := range c.keys {
			if err := ctx.Err(); err != nil {
				return err
			}
			stamp := func() uint32 { return uint32(time.Since(l.session.start).Milliseconds()) }
			if err := out.key(stamp(), code, keyPressed); err != nil {
				return err
			}
			// A successful press changes the field even if its release fails.
			if code == backspaceCode {
				l.typed = l.typed[:len(l.typed)-1]
			} else {
				l.typed = append(l.typed, c.text[i])
			}
			// Always release an accepted press, even if cancellation arrived during it.
			if err := out.key(stamp(), code, keyReleased); err != nil {
				return err
			}
			sent++
			if sent%flushEvery == 0 {
				if err := out.roundtrip(); err != nil {
					return err
				}
			}
			if err := sleep(ctx, l.delay); err != nil {
				return err
			}
		}
	}
	if err := out.roundtrip(); err != nil {
		return err
	}
	return ctx.Err()
}
