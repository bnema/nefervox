package vkbd

import (
	"context"
	"fmt"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"

	vkbdmocks "bnema.dev/nefervox/internal/mocks/vkbd"
)

func TestSessionSequence(t *testing.T) {
	for _, text := range []string{"hello, world!", "élan l'é\n€\u009b"} {
		t.Run(text, func(t *testing.T) {
			var maps []string
			var codes, states []uint32
			var active []int
			em := vkbdmocks.NewMockEmitter(t)
			em.EXPECT().Keymap(mock.Anything, mock.Anything).Run(func(_ context.Context, km string) { maps = append(maps, km) }).Return(nil).Once()
			em.EXPECT().Modifiers().Return(nil).Once()
			captureKeys(em, captureKey(&maps, &codes, &states, &active))
			em.EXPECT().Finish(mock.Anything).Return(nil).Once()
			em.EXPECT().Close().Return(nil).Once()
			s := newSession(em)
			require.NoError(t, s.typeRunes(context.Background(), []rune(text), Sink{}))
			var want []uint32
			for _, r := range text {
				if r == '\n' || r == '\u009b' {
					r = ' '
				}
				var sym uint32
				_, err := fmt.Sscanf(keysym(r), "0x%x", &sym)
				require.NoError(t, err)
				want = append(want, sym)
			}
			assert.Equal(t, want, pressedSymbols(t, maps, codes, states, active))
			for i := range codes {
				assert.Equal(t, uint32(1-i%2), states[i])
				if i%2 == 1 {
					assert.Equal(t, codes[i-1], codes[i])
				}
			}
			em.AssertNumberOfCalls(t, "Modifiers", 1)
			require.NoError(t, s.close())
			em.AssertNumberOfCalls(t, "Close", 1)
		})
	}
}

func TestSessionStableGrowingMap(t *testing.T) {
	var maps []string
	var codes, states []uint32
	var active []int
	em := vkbdmocks.NewMockEmitter(t)
	captureKeymaps(em, &maps)
	em.EXPECT().Modifiers().Return(nil).Times(5)
	captureKeys(em, captureKey(&maps, &codes, &states, &active))
	em.EXPECT().Finish(mock.Anything).Return(nil).Times(5)
	s := newSession(em)
	ctx := context.Background()
	require.NoError(t, s.typeRunes(ctx, []rune("aé"), Sink{}))
	a, accent := s.mapping.codes['a'], s.mapping.codes['é']
	require.NoError(t, s.typeRunes(ctx, []rune("界"), Sink{}))
	dynamic := s.mapping.codes['界']
	require.NoError(t, s.typeRunes(ctx, []rune("界語aé"), Sink{}))
	assert.Equal(t, dynamic, s.mapping.codes['界'])
	assert.Equal(t, a, s.mapping.codes['a'])
	assert.Equal(t, accent, s.mapping.codes['é'])
	assert.Len(t, maps, 3)
	require.NoError(t, s.typeRunes(ctx, []rune("a界"), Sink{}))
	assert.Len(t, maps, 3)
	require.NoError(t, (&liveText{session: s, typed: []rune("ab")}).Set(ctx, ""))
	output := pressedSymbols(t, maps, codes, states, active)
	assert.Equal(t, []uint32{0xff08, 0xff08}, output[len(output)-2:])
	em.AssertNumberOfCalls(t, "Modifiers", 5)
	assert.Contains(t, maps[0], "key <K1> {[ 0xff08 ]};")
}

func TestSessionOverflow(t *testing.T) {
	var maps []string
	var codes, states []uint32
	var active []int
	em := vkbdmocks.NewMockEmitter(t)
	captureKeymaps(em, &maps)
	em.EXPECT().Modifiers().Return(nil)
	captureKeys(em, captureKey(&maps, &codes, &states, &active))
	em.EXPECT().Finish(mock.Anything).Return(nil)
	s := newSession(em)
	a := s.mapping.codes['a']
	var text []rune
	var want []uint32
	for r := rune(0x4e00); r < 0x4e00+maxKeys+5; r++ {
		text = append(text, r)
		want = append(want, uint32(r)|0x01000000)
	}
	require.NoError(t, s.typeRunes(context.Background(), text, Sink{}))
	assert.Equal(t, want, pressedSymbols(t, maps, codes, states, active))
	assert.Greater(t, len(maps), 1)
	assert.LessOrEqual(t, len(s.mapping.order), maxKeys)
	assert.Equal(t, a, s.mapping.codes['a'])
	for _, km := range maps {
		assert.Contains(t, km, "key <K1> {[ 0xff08 ]};")
	}
}

func TestBackspaceFirst(t *testing.T) {
	var maps []string
	var codes, states []uint32
	var active []int
	em := vkbdmocks.NewMockEmitter(t)
	captureKeymaps(em, &maps)
	em.EXPECT().Modifiers().Return(nil).Times(2)
	captureKeys(em, captureKey(&maps, &codes, &states, &active))
	em.EXPECT().Finish(mock.Anything).Return(nil).Times(2)
	s := newSession(em)
	require.NoError(t, (&liveText{session: s, typed: []rune("x")}).Set(context.Background(), ""))
	require.NoError(t, s.typeRunes(context.Background(), []rune("é"), Sink{}))
	assert.Len(t, maps, 1)
	assert.Equal(t, []uint32{0xff08, 0xe9}, pressedSymbols(t, maps, codes, states, active))
}
