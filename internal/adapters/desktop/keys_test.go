package desktop

import (
	"errors"
	"testing"

	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"

	"bnema.dev/nefervox/internal/adapters/sink/vkbd"
)

func TestKeyboardChord(t *testing.T) {
	failure := errors.New("write failed")
	for _, tt := range []struct {
		name, keys string
		chord      bool
		fail       error
	}{
		{name: "return", keys: "return"},
		{name: "ctrl shift t", keys: "ctrl+shift+t", chord: true},
		{name: "release after failed main press", keys: "ctrl+shift+t", chord: true, fail: failure},
	} {
		t.Run(tt.name, func(t *testing.T) {
			ctx := t.Context()
			k := newKeyboardDeviceDouble(t)
			var tick uint32
			event := func(code, state uint32, err error) *mock.Call {
				tick++
				return k.EXPECT().Key(tick, code, state).Return(err).Once()
			}
			mask := func(value uint32) *mock.Call {
				return k.EXPECT().Modifiers(value, uint32(0), uint32(0), uint32(0)).Return(nil).Once()
			}
			calls := []*mock.Call{k.EXPECT().Keymap(ctx, comboKeymap).Return(nil).Once()}
			if tt.chord {
				calls = append(calls, event(29, 1, nil), mask(4), event(42, 1, nil), mask(5), event(20, 1, tt.fail), event(20, 0, nil), event(42, 0, nil), event(29, 0, nil), mask(0))
			} else {
				calls = append(calls, event(28, 1, nil), event(28, 0, nil))
			}
			mock.InOrder(calls...)
			var now uint32
			s := keyboardState{}
			require.ErrorIs(t, s.press(ctx, k, func() uint32 { now++; return now }, tt.keys), tt.fail)
		})
	}
}

func TestKeyboardMapSwitching(t *testing.T) {
	for _, text := range []string{"aéa", "a\n\t"} {
		t.Run(text, func(t *testing.T) {
			ctx := t.Context()
			k := newKeyboardDeviceDouble(t)
			var tick uint32
			tap := func(code uint32) []*mock.Call {
				tick += 2
				return []*mock.Call{k.EXPECT().Key(tick-1, code, uint32(1)).Return(nil).Once(), k.EXPECT().Key(tick, code, uint32(0)).Return(nil).Once()}
			}
			calls := []*mock.Call{k.EXPECT().Keymap(ctx, comboKeymap).Return(nil).Once()}
			calls = append(calls, tap(28)...)
			calls = append(calls, tap(28)...)
			order, codes := []rune{'a', 'é'}, []uint32{1, 2, 1}
			if text != "aéa" {
				order, codes = []rune{'a', '\n', '\t'}, []uint32{1, 2, 3}
			}
			calls = append(calls, k.EXPECT().Keymap(ctx, vkbd.RuneKeymap(order)).Return(nil).Once())
			for _, code := range codes {
				calls = append(calls, tap(code)...)
			}
			calls = append(calls, k.EXPECT().Keymap(ctx, comboKeymap).Return(nil).Once())
			calls = append(calls, tap(28)...)
			mock.InOrder(calls...)
			var now uint32
			stamp := func() uint32 { now++; return now }
			s := keyboardState{}
			require.NoError(t, s.press(ctx, k, stamp, "return"))
			require.NoError(t, s.press(ctx, k, stamp, "return"))
			require.NoError(t, s.typeText(ctx, k, stamp, text))
			require.NoError(t, s.press(ctx, k, stamp, "return"))
		})
	}
}
