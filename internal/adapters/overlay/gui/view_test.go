package gui

import (
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"

	"bnema.dev/nefervox/internal/domain"
)

func TestModeLabel(t *testing.T) {
	assert.Equal(t, "Desktop", modeLabel(domain.ModeDesktop))
	assert.Equal(t, "Headless", modeLabel(domain.ModeHeadless))
	assert.Empty(t, modeLabel(domain.ModeNone), "dictation shows no label")
}

// Widths of the recording pill in logical pixels, from the CSS above. The
// view test checks the sum against surfaceW.
const (
	pillPadding  = 2 * 16
	pillBorder   = 2 * 2
	pillGap      = 10
	dotWidth     = 10
	waveWidth    = bars*4 + (bars-1)*3
	timeWidth    = 34
	modeWidth    = 64
	recordingMax = pillPadding + pillBorder + dotWidth + modeWidth + waveWidth + timeWidth + 4*pillGap
)

// The recording pill with the widest label must fit the surface.
func TestRecordingPillFitsSurface(t *testing.T) {
	assert.LessOrEqual(t, recordingMax, surfaceW)
}

func TestPhaseLabel(t *testing.T) {
	assert.Equal(t, "Transcribing", phaseLabel(domain.PhaseTranscribing))
	assert.Equal(t, "Working", phaseLabel(domain.PhaseWorking))
}

func TestBubbleText(t *testing.T) {
	assert.Empty(t, bubbleText(""))
	assert.Empty(t, bubbleText(" \n\t\n"))
	assert.Equal(t, "Note written", bubbleText("  Note \t written  "))
	assert.Equal(t, "First line\nSecond line", bubbleText("First   line\n\n  Second line\n"))
	assert.Equal(t, longSummary, bubbleText(longSummary), "never truncated")
	assert.NotContains(t, bubbleText(strings.Repeat("é", 1000)), "…")
	assert.Len(t, []rune(bubbleText(strings.Repeat("é", 1000))), 1000)
}

var messagePhases = []struct {
	name  string
	phase domain.Phase
	kind  bubbleKind
}{
	{"recording", domain.PhaseRecording, bubbleInfo},
	{"transcribing", domain.PhaseTranscribing, bubbleInfo},
	{"working", domain.PhaseWorking, bubbleInfo},
	{"done", domain.PhaseDone, bubbleInfo},
	{"confirm", domain.PhaseConfirm, bubbleConfirm},
	{"error", domain.PhaseError, bubbleError},
}

func TestModelBubbleMessage(t *testing.T) {
	for _, tc := range messagePhases {
		t.Run(tc.name, func(t *testing.T) {
			m := newModel(false)
			m.set(domain.View{Phase: tc.phase, Message: longSummary}, time.Now())
			assert.Equal(t, bubbleMessage{text: longSummary, full: longSummary, kind: tc.kind}, m.message)
			m.set(domain.View{Phase: tc.phase, Message: " \n "}, time.Now())
			assert.Empty(t, m.message.text)
		})
	}
}

func TestLongErrorMessage(t *testing.T) {
	for _, tc := range []struct {
		name, text, want string
	}{
		{"at limit", strings.Repeat("é", 1000), strings.Repeat("é", 1000)},
		{"over limit", strings.Repeat("é", 1001), strings.Repeat("é", 999) + "…"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			assert.Equal(t, tc.want, messageFor(domain.View{Phase: domain.PhaseError, Message: tc.text}).text)
		})
	}
}

// The bubble fades in once it could draw, then stops asking for frames;
// the pill never animates on Done.
func TestBubbleFading(t *testing.T) {
	now := time.Now()
	m := newModel(false)
	m.set(domain.View{Phase: domain.PhaseDone, Message: "Done"}, now)
	assert.False(t, m.animate(now), "the pill is still")
	assert.False(t, m.bubbleFading(now), "not before the bubble can draw")
	m.bubbleAt = now
	assert.True(t, m.bubbleFading(now.Add(bubbleIn/2)))
	assert.False(t, m.animate(now.Add(bubbleIn/2)), "the pill is still")
	assert.False(t, m.bubbleFading(now.Add(bubbleIn+2*tick)))
	m.set(domain.View{Phase: domain.PhaseDone}, now)
	assert.False(t, m.bubbleFading(now), "no summary, no bubble")
}
