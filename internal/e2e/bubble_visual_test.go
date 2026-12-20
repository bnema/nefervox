//go:build e2e && linux

package e2e

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"bnema.dev/zerowrap"
	"github.com/rs/zerolog"
	"github.com/stretchr/testify/require"

	"bnema.dev/nefervox/internal/adapters/overlay/gui"
	"bnema.dev/nefervox/internal/domain"
)

// TestBubbleVisual is an opt-in fixture for an explicitly selected headless
// session. Run the test binary with a clean environment and identical
// WAYLAND_DISPLAY and NVX_BUBBLE_DISPLAY values from session new's JSON.
func TestBubbleVisual(t *testing.T) {
	display := os.Getenv("NVX_BUBBLE_DISPLAY")
	if display == "" {
		t.Skip("requires an explicit headless display")
	}
	require.Equal(t, display, os.Getenv("WAYLAND_DISPLAY"))
	require.Equal(t, filepath.Base(display), display)
	require.Empty(t, os.Getenv("DISPLAY"))
	o := gui.Start(gui.Options{Log: zerowrap.Logger{Logger: zerolog.New(os.Stderr)}})
	defer func() { require.NoError(t, o.Close()); require.NoError(t, o.Err()) }()
	o.Show(domain.View{Phase: domain.PhaseDone, Message: "Your draft is ready to review."})
	o.Show(domain.View{Phase: domain.PhaseError, Message: "Could not save the draft. Check that the destination folder allows writes, then try again."})
	o.Show(domain.View{Phase: domain.PhaseConfirm, Message: "Replace the existing draft? Press the command key to confirm."})
	// Keep the fixture mapped while the operator captures and clicks.
	time.Sleep(7 * time.Second)
}
