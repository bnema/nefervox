package vkbd

import (
	"math"
	"math/rand/v2"
	"time"
)

// Pacing of natural typing. Delays are drawn per key so no two dictations
// type the same way; the whole text still fits Sink.MaxDuration.
const (
	keyMedian  = 7 * time.Millisecond // typical pause between keys
	keySpread  = 0.45                 // log-normal sigma: mostly quick, some slow keys
	burstOdds  = 0.12                 // chance to start a fast run of keys
	burstSpeed = 0.4                  // delay factor inside a run
	hesitOdds  = 0.03                 // chance of a short hesitation
	hesitMin   = 25 * time.Millisecond
	hesitMax   = 70 * time.Millisecond
)

// natural returns the pause after each rune of text. Bursts, hesitations
// and punctuation pauses are random. No pause goes below floor; above it,
// pauses shrink so the total fits limit (0: no limit) when the floor allows.
func natural(text []rune, floor, limit time.Duration, rnd *rand.Rand) []time.Duration {
	out := make([]time.Duration, len(text))
	burst := 0
	for i, r := range text {
		d := time.Duration(float64(keyMedian) * math.Exp(rnd.NormFloat64()*keySpread))
		switch {
		case burst > 0:
			burst--
			d = time.Duration(float64(d) * burstSpeed)
		case rnd.Float64() < burstOdds:
			burst = 2 + rnd.IntN(5)
		}
		switch r {
		case ' ':
			d += between(rnd, 0, 12*time.Millisecond)
		case ',', ';', ':':
			d += between(rnd, 30*time.Millisecond, 90*time.Millisecond)
		case '.', '!', '?', '…':
			d += between(rnd, 70*time.Millisecond, 160*time.Millisecond)
		}
		if rnd.Float64() < hesitOdds {
			d += between(rnd, hesitMin, hesitMax)
		}
		out[i] = d
	}
	if len(out) > 0 { // nothing to wait for after the last key
		out[len(out)-1] = 0
	}
	// Keep the floor, shrink what lies above it until the text fits.
	keys := out[:max(len(out)-1, 0)]
	var extra time.Duration
	for i, d := range keys {
		keys[i] = max(d, floor)
		extra += keys[i] - floor
	}
	room := limit - time.Duration(len(keys))*floor
	if limit > 0 && extra > room {
		scale := max(float64(room), 0) / float64(extra)
		for i, d := range keys {
			keys[i] = floor + time.Duration(float64(d-floor)*scale)
		}
	}
	return out
}

func between(rnd *rand.Rand, lo, hi time.Duration) time.Duration {
	return lo + time.Duration(rnd.Int64N(int64(hi-lo)+1))
}
