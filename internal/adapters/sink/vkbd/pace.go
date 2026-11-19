package vkbd

import (
	"math/rand/v2"
	"time"
	"unicode"
)

// Natural typing goes word by word: the letters of a word come quickly and
// steadily, the pauses fall between words and grow at punctuation. Every
// pause is drawn at random, so no two dictations type the same way.
const (
	letterMin    = 4 * time.Millisecond // inside a word
	letterMax    = 9 * time.Millisecond
	wordMin      = 30 * time.Millisecond // after a space
	wordMax      = 110 * time.Millisecond
	commaMin     = 140 * time.Millisecond // after , ; :
	commaMax     = 280 * time.Millisecond
	sentenceMin  = 260 * time.Millisecond // after . ! ? …
	sentenceMax  = 480 * time.Millisecond
	hesitOdds    = 0.08 // chance to hesitate before a long word
	hesitMin     = 90 * time.Millisecond
	hesitMax     = 220 * time.Millisecond
	longWordRune = 8
)

// natural returns the pause after each rune of text. No pause goes below
// floor. When the total exceeds limit (0: no limit), letters speed up
// first, then the pauses between words shrink, so the rhythm survives.
func natural(text []rune, floor, limit time.Duration, rnd *rand.Rand) []time.Duration {
	letters := make([]time.Duration, len(text))
	pauses := make([]time.Duration, len(text))
	// The pause after a word's last letter comes from the punctuation or
	// space that follows: pauses belong to the rune they follow.
	for i, r := range text {
		letters[i] = between(rnd, letterMin, letterMax)
		switch {
		case r == ',' || r == ';' || r == ':':
			pauses[i] = between(rnd, commaMin, commaMax)
		case r == '.' || r == '!' || r == '?' || r == '…':
			pauses[i] = between(rnd, sentenceMin, sentenceMax)
		case unicode.IsSpace(r) && !afterPunct(text, i):
			pauses[i] = between(rnd, wordMin, wordMax)
			if wordLen(text, i+1) >= longWordRune && rnd.Float64() < hesitOdds {
				pauses[i] += between(rnd, hesitMin, hesitMax)
			}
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

// afterPunct reports whether the space at i follows punctuation, which
// already paused.
func afterPunct(text []rune, i int) bool {
	return i > 0 && unicode.IsPunct(text[i-1])
}

// wordLen is the length of the word starting at i.
func wordLen(text []rune, i int) int {
	n := 0
	for ; i < len(text) && !unicode.IsSpace(text[i]); i++ {
		n++
	}
	return n
}

func between(rnd *rand.Rand, lo, hi time.Duration) time.Duration {
	return lo + time.Duration(rnd.Int64N(int64(hi-lo)+1))
}
