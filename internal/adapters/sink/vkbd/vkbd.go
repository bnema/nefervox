// Package vkbd types text into the focused window through
// zwp_virtual_keyboard_v1, on its own Wayland connection.
package vkbd

import (
	"context"
	"errors"
	"fmt"
	"math/rand/v2"
	"time"
	"unicode"

	"bnema.dev/go-wayland-bindings/client/virtualkeyboard"
	wlproto "bnema.dev/go-wayland-bindings/client/wayland"
	"bnema.dev/libnefer/wayland"
	"golang.org/x/sys/unix"

	"bnema.dev/nefervox/internal/ports"
)

const (
	keymapFormatXkbV1 = 1
	keyReleased       = 0
	keyPressed        = 1
	// flushEvery bounds the keys queued before a roundtrip.
	flushEvery = 64
)

// Sink implements ports.TextSink.
type Sink struct {
	// Delay is the pause after each character, and the shortest pause when
	// Natural; some clients drop keys sent faster than they read them.
	Delay time.Duration
	// Natural types at a random, human-like pace that fits MaxDuration.
	Natural     bool
	MaxDuration time.Duration
}

var _ ports.TextSink = Sink{}

// Emitter is internal plumbing: it isolates protocol output so sessions can be
// exercised without Wayland. It is exported only so its mock can be generated.
type Emitter interface {
	Key(uint32, uint32, uint32) error
	Keymap(context.Context, string) error
	Modifiers() error
	Finish(context.Context) error
	Close() error
}

type waylandEmitter struct {
	conn *wayland.Conn
	kb   *virtualkeyboard.VirtualKeyboard
}

func (e *waylandEmitter) Key(t, code, state uint32) error { return e.kb.Key(t, code, state) }
func (e *waylandEmitter) Keymap(ctx context.Context, km string) error {
	return UploadKeymap(ctx, e.conn, e.kb, km)
}
func (e *waylandEmitter) Modifiers() error { return e.kb.Modifiers(0, 0, 0, 0) }

// canceledRoundtrip keeps normal syncs unbounded until cancellation, then gives
// the compositor one short independent grace period. interrupt must be safe
// concurrently with sync; owner-only connection cleanup is not called here.
func canceledRoundtrip(ctx context.Context, sync func() error, interrupt func() error) error {
	done := make(chan struct{})
	watched := make(chan struct{})
	var interruptErr error
	stop := context.AfterFunc(ctx, func() {
		timer := time.NewTimer(250 * time.Millisecond)
		defer timer.Stop()
		select {
		case <-done:
		case <-timer.C:
			interruptErr = errors.Join(ctx.Err(), context.DeadlineExceeded, interrupt())
		}
		close(watched)
	})
	err := sync()
	close(done)
	if !stop() {
		<-watched
	}
	return errors.Join(err, interruptErr)
}

func (e *waylandEmitter) Finish(ctx context.Context) error {
	return canceledRoundtrip(ctx, e.conn.Roundtrip, e.conn.Display().Close)
}
func (e *waylandEmitter) Close() error {
	// An interrupted roundtrip already closed the display: destroying the
	// keyboard would only add a spurious error over the real cancel cause.
	if e.conn.Display().Closed() {
		return e.conn.Close()
	}
	return errors.Join(e.kb.Destroy(), e.conn.Close())
}

// session is single-owner: bursts and close must not run concurrently.
// A failed burst invalidates the session; callers must close it.
type session struct {
	out      Emitter
	mapping  *keymapState
	start    time.Time
	closed   bool
	closeErr error
}

func newSession(out Emitter) *session {
	return &session{out: out, mapping: newKeymapState(), start: time.Now()}
}
func openSession(ctx context.Context) (_ *session, err error) {
	conn, err := wayland.Connect(ctx, "")
	if err != nil {
		return nil, fmt.Errorf("connect: %w", err)
	}
	defer func() {
		if err != nil {
			err = errors.Join(err, conn.Close())
		}
	}()
	seat, _, err := conn.Bind(wlproto.SeatInterface, 1, wlproto.NewSeat)
	if err != nil {
		return nil, fmt.Errorf("bind wl_seat: %w", err)
	}
	mgr, _, err := conn.Bind(virtualkeyboard.VirtualKeyboardManagerInterface, 1, virtualkeyboard.NewVirtualKeyboardManager)
	if err != nil {
		return nil, fmt.Errorf("compositor has no virtual keyboard: %w", err)
	}
	kb, err := mgr.CreateVirtualKeyboard(seat)
	if err != nil {
		return nil, fmt.Errorf("create virtual keyboard: %w", err)
	}
	return newSession(&waylandEmitter{conn: conn, kb: kb}), nil
}
func (s *session) close() error {
	if !s.closed {
		s.closed = true
		s.closeErr = s.out.Close()
	}
	return s.closeErr
}

// release retries once, then disconnects immediately on any release failure.
func (s *session) release(stamp, code uint32) error {
	if err := s.out.Key(stamp, code, keyReleased); err != nil {
		retry := s.out.Key(stamp, code, keyReleased)
		return errors.Join(err, retry, s.close())
	}
	return nil
}

// Insert retains its one-shot lifetime on top of the reusable session.
func (s Sink) Insert(ctx context.Context, text string) (err error) {
	session, err := openSession(ctx)
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, session.close()) }()
	return session.typeRunes(ctx, normalizeText(text), s)
}

func (s *session) typeRunes(ctx context.Context, text []rune, pacing Sink) error {
	chunks := s.mapping.plan(text)
	return s.send(ctx, chunks, pacing)
}

func (s *session) send(ctx context.Context, chunks []chunk, pacing Sink) error {
	pause := pacing.pauses(chunks)
	n := 0
	for _, c := range chunks {
		if err := ctx.Err(); err != nil {
			return err
		}
		if c.keymap != "" {
			if err := s.out.Keymap(ctx, c.keymap); err != nil {
				return err
			}
		}
		// Physical modifiers still held must not apply, even on reused maps.
		if err := s.out.Modifiers(); err != nil {
			return err
		}
		for i, code := range c.keys {
			if err := ctx.Err(); err != nil {
				return err
			}
			stamp := func() uint32 { return uint32(time.Since(s.start).Milliseconds()) }
			if err := s.out.Key(stamp(), code, keyPressed); err != nil {
				return err
			}
			if err := s.release(stamp(), code); err != nil {
				return err
			}
			if pacing.Natural || (i+1)%flushEvery == 0 {
				if err := s.out.Finish(ctx); err != nil {
					return err
				}
			}
			if err := sleep(ctx, pause(n)); err != nil {
				return err
			}
			n++
		}
		if err := s.out.Finish(ctx); err != nil {
			return err
		}
	}
	return nil
}

// pauses returns the pause after the n-th key.
func (s Sink) pauses(chunks []chunk) func(n int) time.Duration {
	if !s.Natural {
		return func(int) time.Duration { return s.Delay }
	}
	var text []rune
	for _, c := range chunks {
		text = append(text, c.text...)
	}
	ds := natural(text, s.Delay, s.MaxDuration, rand.New(rand.NewPCG(rand.Uint64(), rand.Uint64())))
	return func(n int) time.Duration { return ds[n] }
}

func sleep(ctx context.Context, d time.Duration) error {
	if d <= 0 {
		return nil
	}
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}

// UploadKeymap sends the keymap through a sealed memfd and waits until the
// compositor has it.
func UploadKeymap(ctx context.Context, conn *wayland.Conn, kb *virtualkeyboard.VirtualKeyboard, km string) error {
	fd, err := unix.MemfdCreate("nefervox-keymap", unix.MFD_CLOEXEC|unix.MFD_ALLOW_SEALING)
	if err != nil {
		return fmt.Errorf("keymap memfd: %w", err)
	}
	defer unix.Close(fd)
	data := append([]byte(km), 0)
	if n, err := unix.Write(fd, data); err != nil {
		return fmt.Errorf("write keymap: %w", err)
	} else if n != len(data) {
		return fmt.Errorf("write keymap: short write (%d of %d bytes)", n, len(data))
	}
	if err := sealKeymap(fd); err != nil {
		return err
	}
	if err := kb.Keymap(keymapFormatXkbV1, fd, uint32(len(data))); err != nil {
		return fmt.Errorf("send keymap: %w", err)
	}
	return canceledRoundtrip(ctx, conn.Roundtrip, conn.Display().Close)
}

// sealKeymap makes the keymap immutable: the compositor maps it read-only
// and must not see it change.
func sealKeymap(fd int) error {
	if _, err := unix.FcntlInt(uintptr(fd), unix.F_ADD_SEALS, unix.F_SEAL_SHRINK|unix.F_SEAL_GROW|unix.F_SEAL_WRITE|unix.F_SEAL_SEAL); err != nil {
		return fmt.Errorf("seal keymap: %w", err)
	}
	return nil
}

// normalizeText is the transcript normalization shared by one-shot and live typing.
func normalizeText(text string) []rune {
	runes := []rune(text)
	for i, r := range runes {
		if unicode.IsControl(r) {
			runes[i] = ' '
		}
	}
	return runes
}
