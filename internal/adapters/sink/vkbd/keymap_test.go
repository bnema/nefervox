package vkbd

import (
	"context"
	"fmt"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestSessionSequence(t *testing.T) {
	for _, text := range []string{"hello, world!", "élan l'é\n€\u009b"} {
		t.Run(text, func(t *testing.T) {
			f := &emitterRecord{}
			s := newSession(newEmitter(t, f))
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
			assert.Equal(t, want, f.output)
			for i := range f.codes {
				assert.Equal(t, uint32(1-i%2), f.states[i])
				if i%2 == 1 {
					assert.Equal(t, f.codes[i-1], f.codes[i])
				}
			}
			assert.Equal(t, 1, f.modifiersCount)
			require.NoError(t, s.close())
			assert.Equal(t, 1, f.closes)
		})
	}
}

func TestSessionStableGrowingMap(t *testing.T) {
	f := &emitterRecord{}
	s := newSession(newEmitter(t, f))
	ctx := context.Background()
	require.NoError(t, s.typeRunes(ctx, []rune("aé"), Sink{}))
	a, accent := s.mapping.codes['a'], s.mapping.codes['é']
	require.NoError(t, s.typeRunes(ctx, []rune("界"), Sink{}))
	dynamic := s.mapping.codes['界']
	require.NoError(t, s.typeRunes(ctx, []rune("界語aé"), Sink{}))
	assert.Equal(t, dynamic, s.mapping.codes['界'])
	assert.Equal(t, a, s.mapping.codes['a'])
	assert.Equal(t, accent, s.mapping.codes['é'])
	assert.Len(t, f.maps, 3)
	require.NoError(t, s.typeRunes(ctx, []rune("a界"), Sink{}))
	assert.Len(t, f.maps, 3)
	require.NoError(t, (&liveText{session: s, typed: []rune("ab")}).Set(ctx, ""))
	assert.Equal(t, []uint32{0xff08, 0xff08}, f.output[len(f.output)-2:])
	assert.Equal(t, 5, f.modifiersCount)
	assert.Contains(t, f.maps[0], "key <K1> {[ 0xff08 ]};")
}

func TestSessionOverflow(t *testing.T) {
	f := &emitterRecord{}
	s := newSession(newEmitter(t, f))
	a := s.mapping.codes['a']
	var text []rune
	var want []uint32
	for r := rune(0x4e00); r < 0x4e00+maxKeys+5; r++ {
		text = append(text, r)
		want = append(want, uint32(r)|0x01000000)
	}
	require.NoError(t, s.typeRunes(context.Background(), text, Sink{}))
	assert.Equal(t, want, f.output)
	assert.Greater(t, len(f.maps), 1)
	assert.LessOrEqual(t, len(s.mapping.order), maxKeys)
	assert.Equal(t, a, s.mapping.codes['a'])
	for _, km := range f.maps {
		assert.Contains(t, km, "key <K1> {[ 0xff08 ]};")
	}
}

func TestBackspaceFirst(t *testing.T) {
	f := &emitterRecord{}
	s := newSession(newEmitter(t, f))
	require.NoError(t, (&liveText{session: s, typed: []rune("x")}).Set(context.Background(), ""))
	require.NoError(t, s.typeRunes(context.Background(), []rune("é"), Sink{}))
	assert.Len(t, f.maps, 1)
	assert.Equal(t, []uint32{0xff08, 0xe9}, f.output)
}
