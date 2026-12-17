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

func TestModelSummary(t *testing.T) {
	m := newModel(false)
	m.set(domain.View{Phase: domain.PhaseDone, Message: longSummary}, time.Now())
	assert.Equal(t, longSummary, m.summary())
	m.set(domain.View{Phase: domain.PhaseDone}, time.Now())
	assert.Empty(t, m.summary(), "no summary, no bubble")
	for _, p := range []domain.Phase{domain.PhaseRecording, domain.PhaseTranscribing, domain.PhaseWorking, domain.PhaseConfirm, domain.PhaseError} {
		m.set(domain.View{Phase: p, Message: "a message"}, time.Now())
		assert.Empty(t, m.summary(), "phase %d keeps the pill only", p)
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

func TestConfirmPill(t *testing.T) {
	dot, label := confirmPill("  Close Firefox?\nPress the command key to confirm.  ")
	assert.Contains(t, dot, "background-color:#ffb300")
	assert.Contains(t, dot, "opacity:1.00")
	assert.Equal(t, "Close Firefox? Press the command key to confirm.", label)

	_, label = confirmPill(strings.Repeat("é", 61))
	assert.Equal(t, strings.Repeat("é", 59)+"…", label)
}
