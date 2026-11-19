package vkbd

import (
	"math/rand/v2"
	"time"
)

// Natural typing follows how a sentence is read aloud: the words of a
// phrase come in one steady flow, spaces included, and the pauses fall only
// at punctuation. Every pause is drawn at random, so no two dictations type
// the same way.
const (
	letterMin   = 4 * time.Millisecond // letters and spaces
	letterMax   = 9 * time.Millisecond
	commaMin    = 140 * time.Millisecond // after , ; :
	commaMax    = 280 * time.Millisecond
	sentenceMin = 260 * time.Millisecond // after . ! ? …
	sentenceMax = 480 * time.Millisecond
)

// natural returns the pause after each rune of text. No pause goes below
// floor. When the total exceeds limit (0: no limit), letters speed up
// first, then the punctuation pauses shrink, so the rhythm survives.
func natural(text []rune, floor, limit time.Duration, rnd *rand.Rand) []time.Duration {
	letters := make([]time.Duration, len(text))
	pauses := make([]time.Duration, len(text))
	for i, r := range text {
		letters[i] = between(rnd, letterMin, letterMax)
		switch r {
		case ',', ';', ':':
			pauses[i] = between(rnd, commaMin, commaMax)
		case '.', '!', '?', '…':
			pauses[i] = between(rnd, sentenceMin, sentenceMax)
		}
	}
	// Each key waits floor + letter + pause; letters and pauses only
	// count above the floor. Nothing waits after the last key.
	n := max(len(text)-1, 0)
	for i := range n {
		letters[i] = max(letters[i]-floor, 0)
	}
	if limit > 0 {
		room := limit - time.Duration(n)*floor
		// Letters give way first, then the pauses, so the rhythm survives.
		fit(letters[:n], room-sum(pauses[:n]))
		fit(pauses[:n], room-sum(letters[:n]))
	}
	out := make([]time.Duration, len(text))
	for i := range n {
		out[i] = floor + letters[i] + pauses[i]
	}
	return out
}

// fit scales ds down so they add up to at most room.
func fit(ds []time.Duration, room time.Duration) {
	total := sum(ds)
	if total <= room || total == 0 {
		return
	}
	s := float64(max(room, 0)) / float64(total)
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

func between(rnd *rand.Rand, lo, hi time.Duration) time.Duration {
	return lo + time.Duration(rnd.Int64N(int64(hi-lo)+1))
}
