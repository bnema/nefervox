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
// Typed may be called after Set returns, including after an error. Cancellation
// leaves it usable; after an emitter error only Typed and Close may be used.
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
	// Only output failures invalidate the session, even if they wrap ctx.Err().
	emitterFailed := false
	defer func() {
		if emitterFailed {
			l.failed = err
		}
	}()
	backspaces, insert := domain.Edit(l.Typed(), string(normalizeText(text)))
	if backspaces == 0 && insert == "" {
		return ctx.Err()
	}
	// Plan against a private map: cancellation must not commit maps that were
	// never uploaded. Interrupted plans require a fresh upload before reuse.
	original := l.session.mapping
	planned := &keymapState{codes: make(map[rune]uint32), order: append([]rune(nil), original.order...), seeded: original.seeded, uploaded: original.uploaded}
	for r, code := range original.codes {
		planned.codes[r] = code
	}
	var chunks []chunk
	if backspaces > 0 {
		c := chunk{keys: make([]uint32, backspaces)}
		for i := range c.keys {
			c.keys[i] = backspaceCode
		}
		// The map sent with the backspaces also serves the insert's known runes.
		if !planned.uploaded {
			c.keymap = keymap(planned.order)
			planned.uploaded = true
		}
		chunks = append(chunks, c)
	}
	chunks = append(chunks, planned.plan([]rune(insert))...)
	// If canceled before all planned maps are sent, retain assignments but mark
	// the map for re-upload, including when only backspaces follow.
	complete := false
	defer func() {
		if !complete && !emitterFailed {
			planned.uploaded = false
			l.session.mapping = planned
		}
	}()
	if err := ctx.Err(); err != nil {
		return err
	}
	out := l.session.out
	sent := 0
	defer func() {
		if ctx.Err() != nil && sent > 0 && !emitterFailed {
			if flushErr := out.Finish(ctx); flushErr != nil {
				emitterFailed = true
				err = errors.Join(err, flushErr)
				l.failed = err
			}
		}
	}()
	for _, c := range chunks {
		if err := ctx.Err(); err != nil {
			return err
		}
		if c.keymap != "" {
			if err := out.Keymap(ctx, c.keymap); err != nil {
				emitterFailed = true
				return err
			}
			planned.uploaded = true
		}
		// After the keymap: the compositor rejects modifiers without one.
		// Physical modifiers still held (the bind's Cmd) must not apply.
		if err := out.Modifiers(); err != nil {
			emitterFailed = true
			return err
		}
		for i, code := range c.keys {
			if err := ctx.Err(); err != nil {
				return err
			}
			stamp := func() uint32 { return uint32(time.Since(l.session.start).Milliseconds()) }
			if err := out.Key(stamp(), code, keyPressed); err != nil {
				emitterFailed = true
				return err
			}
			// A successful press changes the field even if its release fails.
			if code == backspaceCode {
				l.typed = l.typed[:len(l.typed)-1]
			} else {
				l.typed = append(l.typed, c.text[i])
			}
			// Always release an accepted press, even if cancellation arrived during it.
			if err := l.session.release(stamp(), code); err != nil {
				emitterFailed = true
				return err
			}
			sent++
			if sent%flushEvery == 0 {
				if err := out.Finish(ctx); err != nil {
					emitterFailed = true
					return errors.Join(err, ctx.Err())
				}
			}
			if err := sleep(ctx, l.delay); err != nil {
				return err
			}
		}
	}
	if err := out.Finish(ctx); err != nil {
		emitterFailed = true
		return errors.Join(err, ctx.Err())
	}
	l.session.mapping = planned
	complete = true
	return ctx.Err()
}
