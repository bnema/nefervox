package vkbd

import (
	"context"
	"fmt"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type fakeEmitter struct {
	maps                          []string
	symbols                       map[uint32]uint32
	output                        []uint32
	states                        []uint32
	codes                         []uint32
	modifiersCount, trips, closes int
}

func (f *fakeEmitter) key(_ uint32, code, state uint32) error {
	f.codes = append(f.codes, code)
	f.states = append(f.states, state)
	if state == keyPressed {
		f.output = append(f.output, f.symbols[code])
	}
	return nil
}
func (f *fakeEmitter) keymap(_ context.Context, km string) error {
	f.maps = append(f.maps, km)
	f.symbols = map[uint32]uint32{}
	for _, line := range strings.Split(km, "\n") {
		var code, sym uint32
		if n, _ := fmt.Sscanf(line, "key <K%d> {[ 0x%x ]};", &code, &sym); n == 2 {
			f.symbols[code] = sym
		}
	}
	return nil
}
func (f *fakeEmitter) finish(context.Context) error { return f.roundtrip() }
func (f *fakeEmitter) modifiers() error             { f.modifiersCount++; return nil }
func (f *fakeEmitter) roundtrip() error             { f.trips++; return nil }
func (f *fakeEmitter) close() error                 { f.closes++; return nil }

func TestSessionSequence(t *testing.T) {
	for _, text := range []string{"hello, world!", "élan l'é\n€\u009b"} {
		t.Run(text, func(t *testing.T) {
			f := &fakeEmitter{}
			s := newSession(f)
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
	f := &fakeEmitter{}
	s := newSession(f)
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
	require.NoError(t, s.backspace(ctx, 2))
	assert.Equal(t, []uint32{0xff08, 0xff08}, f.output[len(f.output)-2:])
	assert.Equal(t, 5, f.modifiersCount)
	assert.Contains(t, f.maps[0], "key <K1> {[ 0xff08 ]};")
}

func TestSessionOverflow(t *testing.T) {
	f := &fakeEmitter{}
	s := newSession(f)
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
	f := &fakeEmitter{}
	s := newSession(f)
	require.NoError(t, s.backspace(context.Background(), 1))
	require.NoError(t, s.typeRunes(context.Background(), []rune("é"), Sink{}))
	assert.Len(t, f.maps, 1)
	assert.Equal(t, []uint32{0xff08, 0xe9}, f.output)
}
