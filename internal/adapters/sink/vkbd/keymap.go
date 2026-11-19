package vkbd

import (
	"fmt"
	"strings"
	"unicode"
)

// maxKeys bounds the keys of one keymap; longer alphabets are split in
// several keymaps, uploaded in turn.
const maxKeys = 200

// chunk is a run of text typed with one keymap. keys[i] is the evdev code
// of text[i].
type chunk struct {
	keymap string
	keys   []uint32
	text   []rune
}

// plan splits text into chunks whose distinct characters fit one keymap.
// Each character gets its own key whose only symbol is that character, so
// the user's layout (dead keys, AltGr) never changes what is typed.
func plan(text string) []chunk {
	var out []chunk
	var cur chunk
	codes := map[rune]uint32{}
	var order []rune
	flush := func() {
		if len(cur.keys) > 0 {
			cur.keymap = keymap(order)
			out = append(out, cur)
		}
		cur, codes, order = chunk{}, map[rune]uint32{}, nil
	}
	for _, r := range text {
		if unicode.IsControl(r) { // controls: typed as a space
			r = ' '
		}
		code, ok := codes[r]
		if !ok {
			if len(order) == maxKeys {
				flush()
			}
			order = append(order, r)
			code = uint32(len(order)) // evdev code; the xkb keycode is code+8
			codes[r] = code
		}
		cur.keys = append(cur.keys, code)
		cur.text = append(cur.text, r)
	}
	flush()
	return out
}

// keymap is an xkb keymap with one key per rune, in order.
func keymap(runes []rune) string {
	var b strings.Builder
	b.WriteString("xkb_keymap {\nxkb_keycodes \"nefervox\" {\nminimum = 8;\n")
	fmt.Fprintf(&b, "maximum = %d;\n", len(runes)+9)
	for i := range runes {
		fmt.Fprintf(&b, "<K%d> = %d;\n", i+1, i+9)
	}
	b.WriteString("};\nxkb_types \"nefervox\" { include \"complete\" };\n")
	b.WriteString("xkb_compatibility \"nefervox\" { include \"complete\" };\n")
	b.WriteString("xkb_symbols \"nefervox\" {\n")
	for i, r := range runes {
		fmt.Fprintf(&b, "key <K%d> {[ %s ]};\n", i+1, keysym(r))
	}
	b.WriteString("};\n};\n")
	return b.String()
}

// keysym names a rune for xkbcommon: Latin-1 printable runes use their own
// value, others the Unicode keysym range.
func keysym(r rune) string {
	if r >= 0x20 && r <= 0x7e || r >= 0xa0 && r <= 0xff {
		return fmt.Sprintf("0x%x", r)
	}
	return fmt.Sprintf("0x%x", 0x01000000|r)
}
