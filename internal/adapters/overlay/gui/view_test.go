package gui

import (
	"strings"
	"testing"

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

func TestDoneLabel(t *testing.T) {
	assert.Equal(t, "✓", doneLabel(""))
	assert.Equal(t, "✓ Note written", doneLabel("Note\nwritten"))
	assert.Equal(t, "✓ "+strings.Repeat("é", 59)+"…", doneLabel(strings.Repeat("é", 100)))
}

func TestConfirmPill(t *testing.T) {
	dot, label := confirmPill("  Close Firefox?\nPress the command key to confirm.  ")
	assert.Contains(t, dot, "background-color:#ffb300")
	assert.Contains(t, dot, "opacity:1.00")
	assert.Equal(t, "Close Firefox? Press the command key to confirm.", label)

	_, label = confirmPill(strings.Repeat("é", 61))
	assert.Equal(t, strings.Repeat("é", 59)+"…", label)
}
