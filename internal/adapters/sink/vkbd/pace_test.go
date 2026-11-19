package vkbd

import (
	"math/rand/v2"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
)

func sum(ds []time.Duration) (t time.Duration) {
	for _, d := range ds {
		t += d
	}
	return t
}

func TestNaturalFitsLimitAndFloor(t *testing.T) {
	text := []rune(strings.Repeat("Bonjour, ceci est un test. ", 40))
	ds := natural(text, 2*time.Millisecond, 1500*time.Millisecond, rand.New(rand.NewPCG(1, 2)))
	assert.Len(t, ds, len(text))
	assert.Zero(t, ds[len(ds)-1])
	for _, d := range ds[:len(ds)-1] {
		assert.GreaterOrEqual(t, d, 2*time.Millisecond)
	}
	// The floor may push a long text past the limit, never further.
	assert.LessOrEqual(t, sum(ds), max(1500*time.Millisecond, time.Duration(len(text))*2*time.Millisecond))
}

func TestNaturalPausesAfterPunctuation(t *testing.T) {
	text := []rune("salut. ok")
	ds := natural(text, 0, 0, rand.New(rand.NewPCG(3, 4)))
	assert.GreaterOrEqual(t, ds[5], 70*time.Millisecond) // after '.'
}

func TestNaturalIsRandom(t *testing.T) {
	text := []rune("une phrase assez longue pour varier")
	a := natural(text, 0, 0, rand.New(rand.NewPCG(1, 1)))
	b := natural(text, 0, 0, rand.New(rand.NewPCG(2, 2)))
	assert.NotEqual(t, a, b)
}
