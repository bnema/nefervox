package main

import (
	"context"
	"errors"
	"os"
	"time"

	"bnema.dev/zerowrap"

	"bnema.dev/nefervox/internal/adapters/desktop"
	"bnema.dev/nefervox/internal/adapters/highlight"
)

// desktopResources are the Wayland clients desktop commands use. Both
// connect on first use and live until the process ends; a kept highlight
// clears itself after its linger.
type desktopResources struct {
	display     string
	highlighter *highlight.Lazy
	capture     *desktop.WaylandOutputCapture
}

func newDesktopResources() *desktopResources {
	display := os.Getenv("WAYLAND_DISPLAY")
	return &desktopResources{
		display:     display,
		highlighter: highlight.NewLazy(display),
		capture:     desktop.NewWaylandOutputCapture(display),
	}
}

func (r *desktopResources) executors(session, hands string, linger time.Duration, log zerowrap.Logger) desktop.Executors {
	return desktop.Executors{Opts: desktop.Options{
		NeferWL:     desktop.NeferWLOptions{SessionID: session, RuntimeDir: os.Getenv("XDG_RUNTIME_DIR")},
		Display:     r.display,
		Hands:       hands,
		Highlighter: r.highlighter,
		Linger:      linger,
		Capture:     r.capture,
		Log:         log,
	}}
}

// WaitHighlight returns once no highlight is shown, or when ctx ends.
func (r *desktopResources) WaitHighlight(ctx context.Context) error {
	return r.highlighter.Wait(ctx)
}

// Close removes any highlight and closes both connections.
func (r *desktopResources) Close() error {
	return errors.Join(r.highlighter.Close(), r.capture.Close())
}
