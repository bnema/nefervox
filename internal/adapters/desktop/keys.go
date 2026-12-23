package desktop

import (
	"context"
	"errors"
	"strings"

	"bnema.dev/go-wayland-bindings/client/virtualkeyboard"
	"bnema.dev/libnefer/wayland"

	"bnema.dev/nefervox/internal/adapters/sink/vkbd"
	"bnema.dev/nefervox/internal/domain"
)

const comboKeymap = `xkb_keymap {
 xkb_keycodes { include "evdev" };
 xkb_types { include "complete" };
 xkb_compat { include "complete" };
 xkb_symbols { include "pc+us+inet(evdev)" };
 xkb_geometry { include "pc(pc105)" };
};`

type keyboardDevice interface {
	Keymap(context.Context, string) error
	Key(t, code, state uint32) error
	Modifiers(depressed, latched, locked, group uint32) error
}

type handKeyboard struct {
	conn     *wayland.Conn
	validate func() error
	*virtualkeyboard.VirtualKeyboard
}

func (k handKeyboard) Keymap(ctx context.Context, km string) error {
	return vkbd.UploadKeymap(ctx, k.conn, k.VirtualKeyboard, km)
}

func (k handKeyboard) Key(t, code, state uint32) error {
	if state != 0 {
		if err := k.validate(); err != nil {
			return err
		}
	}
	return k.VirtualKeyboard.Key(t, code, state)
}

// Linux evdev codes, before the XKB offset of 8.
var keyCodes = map[string]uint32{
	"a": 30, "b": 48, "c": 46, "d": 32, "e": 18, "f": 33, "g": 34, "h": 35, "i": 23, "j": 36, "k": 37, "l": 38, "m": 50, "n": 49, "o": 24, "p": 25, "q": 16, "r": 19, "s": 31, "t": 20, "u": 22, "v": 47, "w": 17, "x": 45, "y": 21, "z": 44,
	"0": 11, "1": 2, "2": 3, "3": 4, "4": 5, "5": 6, "6": 7, "7": 8, "8": 9, "9": 10,
	"f1": 59, "f2": 60, "f3": 61, "f4": 62, "f5": 63, "f6": 64, "f7": 65, "f8": 66, "f9": 67, "f10": 68, "f11": 87, "f12": 88,
	"return": 28, "escape": 1, "tab": 15, "backspace": 14, "delete": 111, "home": 102, "end": 107, "page_up": 104, "page_down": 109, "left": 105, "right": 106, "up": 103, "down": 108, "space": 57, "minus": 12, "equal": 13, "comma": 51, "period": 52, "slash": 53,
}

type keyModifier struct{ code, mask uint32 }

var keyModifiers = map[string]keyModifier{"ctrl": {29, 4}, "shift": {42, 1}, "alt": {56, 8}, "super": {125, 64}}

func sendChord(k keyboardDevice, stamp func() uint32, mods []keyModifier, code uint32) (err error) {
	if len(mods) > 0 {
		defer func() { err = errors.Join(err, k.Modifiers(0, 0, 0, 0)) }()
	}
	var mask uint32
	for _, m := range mods {
		// Even a failed press can have made it onto the wire.
		defer func() { err = errors.Join(err, k.Key(stamp(), m.code, 0)) }()
		if err = k.Key(stamp(), m.code, 1); err != nil {
			return err
		}
		mask |= m.mask
		if err = k.Modifiers(mask, 0, 0, 0); err != nil {
			return err
		}
	}
	return tapKey(k, stamp, code)
}

func tapKey(k keyboardDevice, stamp func() uint32, code uint32) error {
	return errors.Join(k.Key(stamp(), code, 1), k.Key(stamp(), code, 0))
}

type keyboardState struct{ combo bool }

func (s *keyboardState) press(ctx context.Context, k keyboardDevice, stamp func() uint32, keys string) error {
	parts := strings.Split(keys, "+")
	code := keyCodes[parts[len(parts)-1]]
	if code == 0 {
		return domain.ErrBadToolCall
	}
	var mask uint32
	var mods []keyModifier
	for _, part := range parts[:len(parts)-1] {
		m, ok := keyModifiers[part]
		if !ok || mask&m.mask != 0 {
			return domain.ErrBadToolCall
		}
		mask |= m.mask
		mods = append(mods, m)
	}
	if !s.combo {
		if err := k.Keymap(ctx, comboKeymap); err != nil {
			return err
		}
		s.combo = true
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	return sendChord(k, stamp, mods, code)
}

func (s *keyboardState) typeText(ctx context.Context, k keyboardDevice, stamp func() uint32, text string) error {
	runes := []rune(text)
	if len(runes) == 0 || len(runes) > 4096 {
		return domain.ErrBadToolCall
	}
	for len(runes) > 0 {
		if err := ctx.Err(); err != nil {
			return err
		}
		codes := make(map[rune]uint32)
		var order []rune
		n := 0
		for _, r := range runes {
			if codes[r] == 0 {
				if len(order) == 200 {
					break
				}
				order = append(order, r)
				codes[r] = uint32(len(order))
			}
			n++
		}
		s.combo = false
		if err := k.Keymap(ctx, vkbd.RuneKeymap(order)); err != nil {
			return err
		}
		for _, r := range runes[:n] {
			if err := ctx.Err(); err != nil {
				return err
			}
			if err := tapKey(k, stamp, codes[r]); err != nil {
				return err
			}
		}
		runes = runes[n:]
	}
	return nil
}
