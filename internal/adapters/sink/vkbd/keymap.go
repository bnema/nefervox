package vkbd

import (
	"fmt"
	"strings"
	"unicode"
)

// maxKeys includes the fixed BackSpace slot and the seeded printable slots.
const maxKeys = 200
const backspaceCode uint32 = 1

type chunk struct {
	keymap string
	keys   []uint32
	text   []rune
}

type keymapState struct {
	codes    map[rune]uint32
	order    []rune
	seeded   int
	uploaded bool
}

func newKeymapState() *keymapState {
	m := &keymapState{codes: make(map[rune]uint32)}
	// Slot one is reserved for BackSpace, not a transcript control character.
	m.order = append(m.order, '\b')
	for r := rune(' '); r <= '~'; r++ {
		m.add(r)
	}
	french := "àâäçéèêëîïôöùûüÿœæ"
	for _, r := range french + strings.ToUpper(french) + "«»’…€" {
		m.add(r)
	}
	m.seeded = len(m.order)
	return m
}

func (m *keymapState) add(r rune) uint32 {
	if code, ok := m.codes[r]; ok {
		return code
	}
	m.order = append(m.order, r)
	code := uint32(len(m.order))
	m.codes[r] = code
	return code
}

// plan snapshots each map before using it. On overflow, all non-seeded
// slots are cleared and reused in encounter order; seeded codes never move.
// The replacement map is uploaded before any keys using the reassigned slots.
func (m *keymapState) plan(text []rune) []chunk {
	var out []chunk
	var cur chunk
	dirty := !m.uploaded
	flush := func() {
		if len(cur.keys) == 0 {
			return
		}
		if dirty {
			cur.keymap = keymap(m.order)
			m.uploaded = true
			dirty = false
		}
		out = append(out, cur)
		cur = chunk{}
	}
	for _, r := range text {
		if unicode.IsControl(r) {
			r = ' '
		}
		code, ok := m.codes[r]
		if !ok {
			if len(m.order) == maxKeys {
				flush()
				for _, old := range m.order[m.seeded:] {
					delete(m.codes, old)
				}
				m.order = m.order[:m.seeded]
			}
			code = m.add(r)
			dirty = true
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
	if r == '\n' {
		return "Return"
	}
	if r == '\t' {
		return "Tab"
	}
	if r == '\b' {
		return "0xff08"
	}
	if r >= 0x20 && r <= 0x7e || r >= 0xa0 && r <= 0xff {
		return fmt.Sprintf("0x%x", r)
	}
	return fmt.Sprintf("0x%x", 0x01000000|r)
}

// RuneKeymap builds an XKB map assigning evdev codes 1..len(runes) in order.
// Callers must bound the slice to at most 200 distinct runes.
func RuneKeymap(runes []rune) string { return keymap(runes) }
