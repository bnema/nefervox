package gui

import (
	"testing"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/require"
)

func TestFrameClockAcrossWakes(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var clock frameClock
		defer clock.stop()
		require.Nil(t, clock.arm(time.Now(), 0))
		start := time.Now()
		frames := clock.arm(start, tick)
		for range 20 {
			time.Sleep(time.Millisecond)
			require.Equal(t, frames, clock.arm(time.Now(), tick))
		}
		require.Equal(t, start.Add(tick), <-frames)
		clock.fired()
		clock.arm(time.Now(), tick)
		require.Nil(t, clock.arm(time.Now(), 0))
		time.Sleep(2 * tick)
		select {
		case <-frames:
			t.Fatal("idle clock fired")
		default:
		}
		start = time.Now()
		clock.arm(start, time.Second)
		clock.arm(start, tick)
		require.Equal(t, start.Add(tick), <-frames)
	})
}
