package gui

import (
	"fmt"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"bnema.dev/nefervox/internal/domain"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestMessageStackOrderAndSlide(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var s messageStack
		s.add(bubbleMessage{}, time.Now())
		assert.Empty(t, s.entries)
		for i := 1; i <= 6; i++ {
			s.add(bubbleMessage{text: fmt.Sprint(i)}, time.Now())
			if i > 1 {
				assert.Zero(t, s.entries[1].slot(time.Now()))
				time.Sleep(bubbleIn / 2)
				assert.InDelta(t, 0.75, s.entries[1].slot(time.Now()), 0.001)
			}
			time.Sleep(bubbleIn)
		}
		require.Len(t, s.entries, stackLimit)
		for i, e := range s.entries {
			assert.Equal(t, uint64(6-i), e.id)
			assert.Equal(t, fmt.Sprint(6-i), e.message.text)
			assert.Equal(t, float64(i), e.slot(time.Now()))
		}
	})
}

func TestMessageStackFade(t *testing.T) {
	for _, tc := range []struct {
		name string
		msg  bubbleMessage
		hold time.Duration
	}{
		{"info", bubbleMessage{text: "Info"}, 8 * time.Second},
		{"short error", bubbleMessage{text: "Error", kind: bubbleError}, 4 * time.Second},
		{"long error", bubbleMessage{text: strings.Repeat("é", 500), full: strings.Repeat("é", 500), kind: bubbleError}, 15 * time.Second},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				var s messageStack
				s.add(tc.msg, time.Now())
				time.Sleep(tc.hold)
				assert.Equal(t, 1.0, s.opacity(s.entries[0], time.Now()))
				time.Sleep(stackFade / 2)
				assert.Equal(t, 0.5, s.opacity(s.entries[0], time.Now()))
				time.Sleep(stackFade / 2)
				s.expire(time.Now())
				assert.Empty(t, s.entries)
			})
		})
	}
}

func TestMessageStackHoverPausesAllFades(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var s messageStack
		s.add(bubbleMessage{text: "First"}, time.Now())
		time.Sleep(stackHold + stackFade/2)
		s.hover(true, time.Now())
		time.Sleep(time.Hour)
		s.add(bubbleMessage{text: "While hovered"}, time.Now())
		time.Sleep(time.Hour)
		s.hover(true, time.Now())
		assert.Equal(t, 1.0, s.opacity(s.entries[0], time.Now()))
		assert.Equal(t, 0.5, s.opacity(s.entries[1], time.Now()))
		s.hover(false, time.Now())
		time.Sleep(stackFade / 2)
		s.expire(time.Now())
		require.Len(t, s.entries, 1)
		assert.Equal(t, 1.0, s.opacity(s.entries[0], time.Now()))
		time.Sleep(stackHold)
		assert.Equal(t, 0.5, s.opacity(s.entries[0], time.Now()))
	})
}

func TestPendingConfirmationReplacedOnResolution(t *testing.T) {
	for _, result := range []string{"Confirmed", "Declined", "Timed out", "Canceled"} {
		t.Run(result, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				m := newModel(false)
				m.set(domain.View{Phase: domain.PhaseConfirm, Message: "Proceed?"}, time.Now())
				m.stack.hover(true, time.Now())
				time.Sleep(time.Minute)
				m.stack.hover(false, time.Now())
				m.stack.expire(time.Now())
				require.Len(t, m.stack.entries, 1)
				assert.Equal(t, 1.0, m.stack.opacity(m.stack.entries[0], time.Now()))
				m.set(domain.View{Phase: domain.PhaseWorking, Message: result}, time.Now())
				require.Len(t, m.stack.entries, 1)
				assert.Equal(t, bubbleInfo, m.stack.entries[0].message.kind)
				assert.Equal(t, result, m.stack.entries[0].message.text)
				time.Sleep(stackHold + stackFade)
				m.stack.expire(time.Now())
				assert.Empty(t, m.stack.entries)
			})
		})
	}
}
