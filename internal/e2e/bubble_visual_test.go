//go:build e2e && linux

package e2e

import (
	"bytes"
	"context"
	"image/png"
	"os"
	"strings"
	"sync"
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
// this test. The logged control socket can be used to inspect the fixture.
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
	presented := make(chan struct{})
	var once sync.Once
	o := gui.Start(gui.Options{Display: display, Log: zerowrap.Logger{Logger: zerolog.New(os.Stderr)},
		OnReportFrame: func() { once.Do(func() { close(presented) }) }})
	defer func() { require.NoError(t, o.Close()); require.NoError(t, o.Err()) }()
	o.Show(domain.View{Phase: domain.PhaseDone, Message: "Your draft is ready to review."})
	o.Show(domain.View{Phase: domain.PhaseError, Message: "Could not save the draft. Check that the destination folder allows writes, then try again."})
	o.Show(domain.View{Phase: domain.PhaseConfirm, Message: "Replace the existing draft? Press the command key to confirm."})
	// Keep the fixture mapped while the operator captures and clicks.
	time.Sleep(7 * time.Second)

	report := "# Draft review\n\nThe draft is **ready** for review. Open `draft.md` or see [the guide](https://example.com/guide).\n\n" +
		"## Checks\n- Confirm the **names** and dates\n* Run `make check` before sharing\n1. Fix the figures\n2. Send it to [Ana](mailto:ana@example.com)\n\n" +
		strings.Repeat("The draft is ready for review. Check the names, dates, and figures before sharing.\n", 30)
	o.Show(domain.View{Phase: domain.PhaseDone, Report: true, Message: report})
	select {
	case <-presented:
	case <-ctx.Done():
		t.Fatal("report frame was not presented")
	}
	c, err := s.Dial(ctx)
	require.NoError(t, err)
	defer c.Close()
	shots, err := c.Shot(ctx, nil, true, 3*time.Second)
	require.NoError(t, err)
	require.Len(t, shots, 1)
	img, err := png.Decode(bytes.NewReader(shots[0].PNG))
	require.NoError(t, err)
	require.Equal(t, 1024, img.Bounds().Dx())
	require.Equal(t, 640, img.Bounds().Dy())
	const dir = "/tmp/nvx-bubbles"
	const path = dir + "/report.png"
	require.NoError(t, os.MkdirAll(dir, 0700))
	f, err := os.CreateTemp(dir, ".report-*.png")
	require.NoError(t, err)
	defer os.Remove(f.Name())
	_, err = f.Write(shots[0].PNG)
	closeErr := f.Close()
	require.NoError(t, err)
	require.NoError(t, closeErr)
	require.NoError(t, os.Rename(f.Name(), path))
	t.Logf("report screenshot: %s", path)
}

func TestReportOwnerDrain(t *testing.T) {
	for _, dismiss := range []string{"click", "concurrent close"} {
		t.Run(dismiss, func(t *testing.T) {
			bin, err := session.ResolveBin()
			if err != nil {
				t.Skipf("neferwl unavailable: %v", err)
			}
			isolate(t)
			ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
			defer cancel()
			s, err := session.Start(ctx, session.Options{Bin: bin, Size: "1024x640", TTL: time.Minute})
			require.NoError(t, err)
			t.Cleanup(func() { require.NoError(t, s.Close()) })
			presented := make(chan int32, 1)
			var once sync.Once
			o := gui.Start(gui.Options{Top: true, Display: waylandSocket(t, s.RuntimeDir),
				OnReportGeometry: func(width int32) { once.Do(func() { presented <- width }) }})
			t.Cleanup(func() { require.NoError(t, o.Close()); require.NoError(t, o.Err()) })
			o.Show(domain.View{Phase: domain.PhaseDone, Report: true, Message: "Persistent report"})
			drained := o.Drain()
			var width int32
			select {
			case width = <-presented:
			case <-drained:
				t.Fatal("drained before presenting the report")
			case <-ctx.Done():
				t.Fatal("report frame was not presented")
			}
			require.True(t, o.Reporting())
			select {
			case <-drained:
				t.Fatal("drained while the report was open")
			default:
			}
			if dismiss == "click" {
				c, err := s.Dial(ctx)
				require.NoError(t, err)
				defer c.Close()
				// The report can use fallback sizing if output geometry isn't
				// known at open. Use the actual presented width, not 460px.
				_, err = c.PointerMove(ctx, (1024+int(width))/2-26, 129)
				require.NoError(t, err)
				_, err = c.PointerClick(ctx, "left")
				require.NoError(t, err)
			} else {
				closed := make(chan error, 1)
				go func() { closed <- o.Close() }()
				select {
				case err := <-closed:
					require.NoError(t, err)
				case <-ctx.Done():
					t.Fatal("Close did not return")
				}
			}
			select {
			case <-drained:
			case <-ctx.Done():
				t.Fatal("owner did not drain after dismissal")
			}
			require.False(t, o.Reporting())
		})
	}
}
