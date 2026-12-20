//go:build e2e && linux

package e2e

import (
	"context"
	"os"
	"testing"
	"time"

	"bnema.dev/libnefer/session"
	"bnema.dev/zerowrap"
	"github.com/rs/zerolog"
	"github.com/stretchr/testify/require"

	"bnema.dev/nefervox/internal/adapters/overlay/gui"
	"bnema.dev/nefervox/internal/domain"
)

// TestBubbleVisual renders only on a private headless compositor owned by
// this test. The logged control socket can be used to capture the fixture.
func TestBubbleVisual(t *testing.T) {
	if os.Getenv("NEFERVOX_E2E_VISUAL") != "1" {
		t.Skip("set NEFERVOX_E2E_VISUAL=1 to run the private headless visual fixture")
	}
	bin, err := session.ResolveBin()
	if err != nil {
		t.Skipf("neferwl unavailable: %v", err)
	}
	isolate(t)
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	s, err := session.Start(ctx, session.Options{Bin: bin, Size: "1024x640", TTL: 120 * time.Second})
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, s.Close()) })
	display := waylandSocket(t, s.RuntimeDir)
	t.Logf("headless fixture: session=%s control=%s display=%s", s.ID, s.Control, display)
	o := gui.Start(gui.Options{Display: display, Log: zerowrap.Logger{Logger: zerolog.New(os.Stderr)}})
	defer func() { require.NoError(t, o.Close()); require.NoError(t, o.Err()) }()
	o.Show(domain.View{Phase: domain.PhaseDone, Message: "Your draft is ready to review."})
	o.Show(domain.View{Phase: domain.PhaseError, Message: "Could not save the draft. Check that the destination folder allows writes, then try again."})
	o.Show(domain.View{Phase: domain.PhaseConfirm, Message: "Replace the existing draft? Press the command key to confirm."})
	// Keep the fixture mapped while the operator captures and clicks.
	time.Sleep(7 * time.Second)
}
