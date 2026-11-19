// Package vkbd types text into the focused window through
// zwp_virtual_keyboard_v1, on its own Wayland connection.
package vkbd

import (
	"context"
	"errors"
	"fmt"
	"time"

	"bnema.dev/go-wayland-bindings/client/virtualkeyboard"
	"bnema.dev/go-wayland-bindings/client/wayland"
	"bnema.dev/neferclient"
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
	// Delay is the pause after each character; some clients drop keys sent
	// faster than they read them.
	Delay time.Duration
}

var _ ports.TextSink = Sink{}

// Insert types text into the focused window.
func (s Sink) Insert(ctx context.Context, text string) (err error) {
	conn, err := neferclient.Connect(ctx, "")
	if err != nil {
		return fmt.Errorf("connect: %w", err)
	}
	defer func() { err = errors.Join(err, conn.Close()) }()
	seat, _, err := conn.Bind(wayland.SeatInterface, 1, wayland.NewSeat)
	if err != nil {
		return fmt.Errorf("bind wl_seat: %w", err)
	}
	mgr, _, err := conn.Bind(virtualkeyboard.VirtualKeyboardManagerInterface, 1, virtualkeyboard.NewVirtualKeyboardManager)
	if err != nil {
		return fmt.Errorf("compositor has no virtual keyboard: %w", err)
	}
	kb, err := mgr.CreateVirtualKeyboard(seat)
	if err != nil {
		return fmt.Errorf("create virtual keyboard: %w", err)
	}
	defer func() { _ = kb.Destroy(); _ = conn.Roundtrip() }()
	start := time.Now()
	stamp := func() uint32 { return uint32(time.Since(start).Milliseconds()) }
	for _, c := range plan(text) {
		if err := upload(conn, kb, c.keymap); err != nil {
			return err
		}
		// Physical modifiers still held (the bind's Cmd) must not apply.
		if err := kb.Modifiers(0, 0, 0, 0); err != nil {
			return err
		}
		for i, code := range c.keys {
			if err := ctx.Err(); err != nil {
				return err
			}
			if err := kb.Key(stamp(), code, keyPressed); err != nil {
				return err
			}
			if err := kb.Key(stamp(), code, keyReleased); err != nil {
				return err
			}
			if (i+1)%flushEvery == 0 {
				if err := conn.Roundtrip(); err != nil {
					return err
				}
			}
			if s.Delay > 0 {
				time.Sleep(s.Delay)
			}
		}
		if err := conn.Roundtrip(); err != nil {
			return err
		}
	}
	return nil
}

// upload sends the keymap through a sealed memfd and waits until the
// compositor has it.
func upload(conn *neferclient.Conn, kb *virtualkeyboard.VirtualKeyboard, km string) error {
	fd, err := unix.MemfdCreate("nefervox-keymap", unix.MFD_CLOEXEC|unix.MFD_ALLOW_SEALING)
	if err != nil {
		return fmt.Errorf("keymap memfd: %w", err)
	}
	defer unix.Close(fd)
	data := append([]byte(km), 0)
	if _, err := unix.Write(fd, data); err != nil {
		return fmt.Errorf("write keymap: %w", err)
	}
	_, _ = unix.FcntlInt(uintptr(fd), unix.F_ADD_SEALS, unix.F_SEAL_SHRINK|unix.F_SEAL_GROW|unix.F_SEAL_WRITE|unix.F_SEAL_SEAL)
	if err := kb.Keymap(keymapFormatXkbV1, fd, uint32(len(data))); err != nil {
		return fmt.Errorf("send keymap: %w", err)
	}
	return conn.Roundtrip()
}
