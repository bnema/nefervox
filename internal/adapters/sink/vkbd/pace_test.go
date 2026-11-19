package vkbd

import (
	"math/rand/v2"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
)

func seeded(a uint64) *rand.Rand { return rand.New(rand.NewPCG(a, a)) }

func TestNaturalPausesOnlyAtPunctuation(t *testing.T) {
	text := []rune("Salut toi, ça va; bien: oui. Vrai! Non? Bon… Oui")
	ds := natural(text, 0, 0, seeded(1))
	for i, r := range text[:len(text)-1] {
		switch r {
		case ',', ';', ':':
			assert.GreaterOrEqual(t, ds[i], commaMin)
		case '.', '!', '?', '…':
			assert.GreaterOrEqual(t, ds[i], sentenceMin)
		default:
			assert.LessOrEqual(t, ds[i], time.Duration(float64(letterMax)*tempoMax), "no pause after %q", r) // spaces included
		}
	}
	assert.Zero(t, ds[len(ds)-1])
}

func TestNaturalFitsLimitKeepingRhythm(t *testing.T) {
	text := []rune(strings.Repeat("Bonjour, ceci est un test. ", 4))
	free := natural(text, 2*time.Millisecond, 0, seeded(2))
	limit := sum(free) / 2
	ds := natural(text, 2*time.Millisecond, limit, seeded(2))
	assert.LessOrEqual(t, sum(ds), limit+time.Millisecond)
	// Same draws, same proportions above the floor: a letter and a pause
	// shrink by the same factor.
	ratio := func(d []time.Duration, i int) float64 { return float64(d[i] - 2*time.Millisecond) }
	assert.InDelta(t, ratio(free, 7)/ratio(free, 1), ratio(ds, 7)/ratio(ds, 1), 0.2)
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

func TestNaturalTempoChangesPerPhrase(t *testing.T) {
	phrase := strings.Repeat("mot ", 20)
	text := []rune(strings.Repeat(phrase+". ", 6))
	ds := natural(text, 0, 0, seeded(5))
	// Mean letter delay of each phrase: they must not all match.
	var means []time.Duration
	var total time.Duration
	n := 0
	for i, r := range text[:len(text)-1] {
		switch r {
		case '.':
			means = append(means, total/time.Duration(n))
			total, n = 0, 0
		default:
			total += ds[i]
			n++
		}
	}
	assert.Len(t, means, 6)
	slowest, fastest := means[0], means[0]
	for _, m := range means {
		slowest, fastest = max(slowest, m), min(fastest, m)
	}
	assert.Greater(t, float64(slowest), 1.3*float64(fastest), "phrases share one tempo: %v", means)
}
