package vkbd

import (
	"math/rand/v2"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
)

func seeded(a uint64) *rand.Rand { return rand.New(rand.NewPCG(a, a)) }

func TestNaturalPausesBetweenWordsNotLetters(t *testing.T) {
	text := []rune("Salut toi, ça va. Oui")
	ds := natural(text, 0, 0, seeded(1))
	for i, r := range text[:len(text)-1] {
		switch r {
		case ' ':
			if text[i-1] == ',' || text[i-1] == '.' {
				assert.Less(t, ds[i], wordMin, "no second pause after punctuation")
			} else {
				assert.GreaterOrEqual(t, ds[i], wordMin)
			}
		case ',':
			assert.GreaterOrEqual(t, ds[i], commaMin)
		case '.':
			assert.GreaterOrEqual(t, ds[i], sentenceMin)
		default:
			assert.LessOrEqual(t, ds[i], letterMax, "letter %q", r)
		}
	}
	assert.Zero(t, ds[len(ds)-1])
}

func TestNaturalFitsLimitLettersFirst(t *testing.T) {
	text := []rune(strings.Repeat("Bonjour, ceci est un test. ", 4))
	free := natural(text, 2*time.Millisecond, 0, seeded(2))
	limit := sum(free) * 3 / 4
	ds := natural(text, 2*time.Millisecond, limit, seeded(2))
	assert.LessOrEqual(t, sum(ds), limit+time.Millisecond)
	assert.Equal(t, 2*time.Millisecond, ds[1], "letters gave way first")
	assert.GreaterOrEqual(t, ds[7], commaMin/2, "pauses mostly kept")
}

func TestNaturalFloorWins(t *testing.T) {
	text := []rune(strings.Repeat("a ", 500))
	ds := natural(text, 2*time.Millisecond, 100*time.Millisecond, seeded(3))
	for _, d := range ds[:len(ds)-1] {
		assert.Equal(t, 2*time.Millisecond, d)
	}
}

func TestNaturalIsRandom(t *testing.T) {
	text := []rune("une phrase, assez longue pour varier.")
	assert.NotEqual(t, natural(text, 0, 0, seeded(1)), natural(text, 0, 0, seeded(2)))
}
