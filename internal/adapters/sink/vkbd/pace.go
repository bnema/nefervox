package vkbd

import (
	"math/rand/v2"
	"time"
)

// Natural typing follows how a sentence is read aloud: the words of a
// phrase come in one steady flow, spaces included, and the pauses fall only
// at punctuation. Each phrase gets its own tempo, drawn again after every
// punctuation mark, and every pause is drawn on its own, so no two phrases
// and no two dictations type the same way.
const (
	letterMin   = 4 * time.Millisecond // letters and spaces, at tempo 1
	letterMax   = 9 * time.Millisecond
	tempoMin    = 0.6 // phrase speed factor: below 1 is faster
	tempoMax    = 1.7
	commaMin    = 140 * time.Millisecond // after , ; :
	commaMax    = 280 * time.Millisecond
	sentenceMin = 260 * time.Millisecond // after . ! ? …
	sentenceMax = 480 * time.Millisecond
)

// natural returns the pause after each rune of text. No pause goes below
// floor. When the total exceeds limit (0: no limit), everything speeds up in
// the same proportion, so the rhythm survives.
func natural(text []rune, floor, limit time.Duration, rnd *rand.Rand) []time.Duration {
	letters := make([]time.Duration, len(text))
	pauses := make([]time.Duration, len(text))
	tempo := newTempo(rnd)
	for i, r := range text {
		letters[i] = time.Duration(float64(between(rnd, letterMin, letterMax)) * tempo)
		switch r {
		case ',', ';', ':':
			pauses[i] = between(rnd, commaMin, commaMax)
			tempo = newTempo(rnd) // the next phrase
		case '.', '!', '?', '…':
			pauses[i] = between(rnd, sentenceMin, sentenceMax)
			tempo = newTempo(rnd)
		}
	}
	// Each key waits floor + letter + pause; letters and pauses only
	// count above the floor. Nothing waits after the last key.
	n := max(len(text)-1, 0)
	for i := range n {
		letters[i] = max(letters[i]-floor, 0)
	}
	if limit > 0 {
		// Letters and pauses shrink together, so the tempo of each phrase
		// and the length of each pause keep their proportions.
		room := limit - time.Duration(n)*floor
		if total := sum(letters[:n]) + sum(pauses[:n]); total > room {
			s := float64(max(room, 0)) / float64(total)
			scale(letters[:n], s)
			scale(pauses[:n], s)
		}
	}
	out := make([]time.Duration, len(text))
	for i := range n {
		out[i] = floor + letters[i] + pauses[i]
	}
	return out
}

func scale(ds []time.Duration, s float64) {
	for i := range ds {
		ds[i] = time.Duration(float64(ds[i]) * s)
	}
}

func sum(ds []time.Duration) (t time.Duration) {
	for _, d := range ds {
		t += d
	}
	return t
}

func newTempo(rnd *rand.Rand) float64 {
	return tempoMin + rnd.Float64()*(tempoMax-tempoMin)
}

func between(rnd *rand.Rand, lo, hi time.Duration) time.Duration {
	return lo + time.Duration(rnd.Int64N(int64(hi-lo)+1))
}
