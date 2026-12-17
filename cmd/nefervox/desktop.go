package main

import (
	"context"
	"errors"
	"os"
	"sync"

	"bnema.dev/nefervox/internal/adapters/desktop"
	"bnema.dev/nefervox/internal/adapters/highlight"
	"bnema.dev/nefervox/internal/domain"
	"bnema.dev/nefervox/internal/ports"
)

// desktopResources are the Wayland clients desktop commands use. Both
// connect on first use and live until the process ends, so a highlight
// stays visible while the summary lingers.
type desktopResources struct {
	highlighter *lazyHighlighter
	capture     *desktop.WaylandCapture
}

func newDesktopResources() *desktopResources {
	display := os.Getenv("WAYLAND_DISPLAY")
	return &desktopResources{
		highlighter: &lazyHighlighter{display: display},
		capture:     desktop.NewWaylandCapture(display),
	}
}

func (r *desktopResources) executors(session string) desktop.Executors {
	return desktop.Executors{Opts: desktop.Options{
		SessionID:   session,
		RuntimeDir:  os.Getenv("XDG_RUNTIME_DIR"),
		Display:     r.highlighter.display,
		Highlighter: r.highlighter,
		Capture:     r.capture,
	}}
}

// Close removes any highlight and closes both connections.
func (r *desktopResources) Close() error {
	return errors.Join(r.highlighter.Close(), r.capture.Close())
}

// lazyHighlighter starts the highlight worker on the first Show only, so a
// command that never highlights opens no surface connection.
type lazyHighlighter struct {
	display string

	mu sync.Mutex
	h  *highlight.Highlighter
}

var _ ports.Highlighter = (*lazyHighlighter)(nil)

func (l *lazyHighlighter) Show(ctx context.Context, h domain.Highlight) error {
	l.mu.Lock()
	if l.h == nil {
		l.h = highlight.Start(l.display)
	}
	hl := l.h
	l.mu.Unlock()
	return hl.Show(ctx, h)
}

func (l *lazyHighlighter) Clear() error {
	l.mu.Lock()
	hl := l.h
	l.mu.Unlock()
	if hl == nil {
		return nil
	}
	return hl.Clear()
}

func (l *lazyHighlighter) Close() error {
	l.mu.Lock()
	hl := l.h
	l.mu.Unlock()
	if hl == nil {
		return nil
	}
	return hl.Close()
}
