package vkbd

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestPlanReusesKeys(t *testing.T) {
	cs := plan("élan l'é")
	require.Len(t, cs, 1)
	// é l a n ' ' l ' é
	assert.Equal(t, []uint32{1, 2, 3, 4, 5, 2, 6, 1}, cs[0].keys)
	km := cs[0].keymap
	assert.Contains(t, km, "key <K1> {[ 0xe9 ]};") // é, Latin-1
	assert.Contains(t, km, "key <K6> {[ 0x27 ]};") // apostrophe, not a dead key
	assert.Contains(t, km, "<K6> = 14;")
	assert.Contains(t, km, "maximum = 15;")
}

func TestPlanUnicodeAndControls(t *testing.T) {
	cs := plan("a\n€\u009b")
	require.Len(t, cs, 1)
	assert.Equal(t, []uint32{1, 2, 3, 2}, cs[0].keys) // C0 and C1 controls become spaces
	assert.Contains(t, cs[0].keymap, "key <K2> {[ 0x20 ]};")
	assert.Contains(t, cs[0].keymap, "key <K3> {[ 0x10020ac ]};")
}

func TestPlanSplitsLargeAlphabets(t *testing.T) {
	var b strings.Builder
	for r := rune(0x4e00); r < 0x4e00+maxKeys+5; r++ {
		b.WriteRune(r)
	}
	cs := plan(b.String())
	require.Len(t, cs, 2)
	assert.Len(t, cs[0].keys, maxKeys)
	assert.Len(t, cs[1].keys, 5)
	assert.Equal(t, uint32(1), cs[1].keys[0])
}
