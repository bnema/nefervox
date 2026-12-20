package desktop

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"strconv"
	"testing"

	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"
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

// keyboardTrace records what a keyboard double receives and decodes each
// press through the keymap active at that time, without the generator.
type keyboardTrace struct {
	maps    []string
	symbols []string // pressed keysyms, as written in the active keymap
	held    map[uint32]bool
	keys    int
}

var keymapLine = regexp.MustCompile(`key <K(\d+)> \{\[ (\S+) \]\};`)

func traceKeyboard(t *testing.T, k *keyboardDeviceDouble, fail func(keys int) error) *keyboardTrace {
	tr := &keyboardTrace{held: map[uint32]bool{}}
	var active map[uint32]string
	k.EXPECT().Keymap(mock.Anything, mock.Anything).RunAndReturn(func(_ context.Context, km string) error {
		tr.maps = append(tr.maps, km)
		active = nil
		if km != comboKeymap {
			active = map[uint32]string{}
			for _, m := range keymapLine.FindAllStringSubmatch(km, -1) {
				n, err := strconv.Atoi(m[1])
				require.NoError(t, err)
				active[uint32(n)] = m[2] // <Kn> is evdev code n
			}
		}
		return nil
	}).Maybe()
	k.EXPECT().Key(mock.Anything, mock.Anything, mock.Anything).RunAndReturn(func(_, code, state uint32) error {
		tr.keys++
		if state == 1 {
			require.False(t, tr.held[code], "key %d pressed twice", code)
			tr.held[code] = true
			sym, ok := active[code]
			if active == nil {
				sym, ok = fmt.Sprintf("evdev %d", code), true
			}
			require.True(t, ok, "code %d is not in the keymap", code)
			tr.symbols = append(tr.symbols, sym)
		} else {
			delete(tr.held, code)
		}
		if fail != nil {
			return fail(tr.keys)
		}
		return nil
	}).Maybe()
	return tr
}

func TestKeyboardTypeText(t *testing.T) {
	for _, tt := range []struct {
		name, text string
		want       []string
		maps       []int // key count of each uploaded rune keymap
	}{
		{name: "ascii and latin-1", text: "aé a", want: []string{"0x61", "0xe9", "0x20", "0x61"}, maps: []int{3}},
		{name: "unicode", text: "€✓", want: []string{"0x10020ac", "0x1002713"}, maps: []int{2}},
		{name: "controls", text: "a\n\tb", want: []string{"0x61", "Return", "Tab", "0x62"}, maps: []int{4}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			k := newKeyboardDeviceDouble(t)
			tr := traceKeyboard(t, k, nil)
			var now uint32
			s := keyboardState{combo: true}
			require.NoError(t, s.typeText(t.Context(), k, func() uint32 { now++; return now }, tt.text))
			require.Equal(t, tt.want, tr.symbols)
			require.Empty(t, tr.held)
			require.Len(t, tr.maps, len(tt.maps))
			for i, n := range tt.maps {
				require.Len(t, keymapLine.FindAllString(tr.maps[i], -1), n)
			}
			require.False(t, s.combo, "the next chord must restore the combo keymap")
		})
	}
}

// A keymap holds at most 200 distinct runes; the 201st starts a new one.
func TestKeyboardTypeTextChunks(t *testing.T) {
	var runes []rune
	var want []string
	for i := range 201 {
		r := rune(0x100 + i) // outside Latin-1: keysym 0x1000100 + i
		runes = append(runes, r)
		want = append(want, fmt.Sprintf("0x%x", 0x01000000|r))
	}
	// Repeating a rune of the first chunk after the boundary needs it again
	// in the second keymap.
	runes = append(runes, runes[0])
	want = append(want, want[0])
	k := newKeyboardDeviceDouble(t)
	tr := traceKeyboard(t, k, nil)
	var now uint32
	s := keyboardState{}
	require.NoError(t, s.typeText(t.Context(), k, func() uint32 { now++; return now }, string(runes)))
	require.Equal(t, want, tr.symbols)
	require.Len(t, tr.maps, 2)
	require.Len(t, keymapLine.FindAllString(tr.maps[0], -1), 200)
	require.Len(t, keymapLine.FindAllString(tr.maps[1], -1), 2)
	require.Empty(t, tr.held)
}

func TestKeyboardTypeTextCanceled(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	k := newKeyboardDeviceDouble(t)
	tr := traceKeyboard(t, k, func(keys int) error {
		if keys == 4 { // after the release of the second rune
			cancel()
		}
		return nil
	})
	var now uint32
	s := keyboardState{}
	err := s.typeText(ctx, k, func() uint32 { now++; return now }, "abcdef")
	require.ErrorIs(t, err, context.Canceled)
	require.Equal(t, []string{"0x61", "0x62"}, tr.symbols)
	require.Empty(t, tr.held, "every pressed key is released")
}

func TestKeyboardReleasesModifiersOnFailure(t *testing.T) {
	failure := errors.New("write failed")
	for _, tt := range []struct {
		name   string
		failAt int // Key call that fails
	}{
		{name: "first modifier", failAt: 1},
		{name: "second modifier", failAt: 2},
		{name: "main key", failAt: 3},
	} {
		t.Run(tt.name, func(t *testing.T) {
			k := newKeyboardDeviceDouble(t)
			var masks []uint32
			k.EXPECT().Modifiers(mock.Anything, uint32(0), uint32(0), uint32(0)).RunAndReturn(func(mask, _, _, _ uint32) error {
				masks = append(masks, mask)
				return nil
			})
			tr := traceKeyboard(t, k, func(keys int) error {
				if keys == tt.failAt {
					return failure
				}
				return nil
			})
			var now uint32
			s := keyboardState{combo: true}
			err := s.press(t.Context(), k, func() uint32 { now++; return now }, "ctrl+shift+t")
			require.ErrorIs(t, err, failure)
			require.Empty(t, tr.held, "pressed keys are released")
			require.Equal(t, uint32(0), masks[len(masks)-1], "the modifier mask is cleared")
			require.Equal(t, []string{"evdev 29", "evdev 42", "evdev 20"}[:tt.failAt], tr.symbols)
		})
	}
}

// Chords use the combo keymap and text a rune keymap; each switch uploads
// the other one again, and nothing is uploaded while the right one is active.
func TestKeyboardMapSwitching(t *testing.T) {
	k := newKeyboardDeviceDouble(t)
	tr := traceKeyboard(t, k, nil)
	var now uint32
	stamp := func() uint32 { now++; return now }
	s := keyboardState{}
	ctx := t.Context()
	require.NoError(t, s.press(ctx, k, stamp, "return"))
	require.NoError(t, s.press(ctx, k, stamp, "return"))
	require.NoError(t, s.typeText(ctx, k, stamp, "aéa"))
	require.NoError(t, s.press(ctx, k, stamp, "return"))
	require.Equal(t, []string{"evdev 28", "evdev 28", "0x61", "0xe9", "0x61", "evdev 28"}, tr.symbols)
	require.Len(t, tr.maps, 3)
	require.Equal(t, comboKeymap, tr.maps[0])
	require.Len(t, keymapLine.FindAllString(tr.maps[1], -1), 2, "one key per distinct rune")
	require.Equal(t, comboKeymap, tr.maps[2])
	require.Empty(t, tr.held)
}
