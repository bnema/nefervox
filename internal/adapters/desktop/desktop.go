// Package desktop drives the user's visible NeferWL desktop through its
// control socket for agent commands.
package desktop

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"time"

	"bnema.dev/libnefer/control"
	"bnema.dev/libnefer/control/unixsock"

	"bnema.dev/nefervox/internal/domain"
	"bnema.dev/nefervox/internal/ports"
)

const (
	// firstResetTimeout bounds the wait for the subscription's first state.
	firstResetTimeout = 2 * time.Second
	// defaultLinger matches the agent.highlight default.
	defaultLinger = 6 * time.Second
)

// Options configures desktop executors.
type Options struct {
	// SessionID is the NeferWL session to control; "" means "desktop".
	SessionID string
	// RuntimeDir holds the session sockets; "" means $XDG_RUNTIME_DIR.
	RuntimeDir string
	// Display is the Wayland display Highlighter and Capture use: a socket
	// name in RuntimeDir or an absolute path; "" means $WAYLAND_DISPLAY.
	// look and highlight fail when it is not the controlled session's.
	Display string
	// Highlighter draws highlights; nil disables highlight.
	Highlighter ports.Highlighter
	// Linger is how long a kept highlight stays after the command; zero
	// means 6 seconds.
	Linger time.Duration
	// Capture captures single windows; nil disables look. It outlives the
	// executors: the caller closes it.
	Capture Capturer
	Log     *slog.Logger
}

// Executors opens desktop executors over the control socket.
type Executors struct{ Opts Options }

var (
	_ ports.Executors = Executors{}
	_ ports.Executor  = (*executor)(nil)
)

func (e Executors) Tools() domain.ToolSet { return domain.DesktopTools() }

// Check verifies that the session's control socket exists, without
// connecting to it.
func (e Executors) Check() error {
	sid, dir, err := e.target()
	if err != nil {
		return err
	}
	path := control.SocketPath(dir, sid)
	if _, err := os.Stat(path); err != nil {
		return fmt.Errorf("%w: no control socket for session %q: set control.desktop = on in NeferWL", domain.ErrDesktopUnavailable, sid)
	}
	return nil
}

func (e Executors) target() (control.SessionID, string, error) {
	id := e.Opts.SessionID
	if id == "" {
		id = "desktop"
	}
	sid, err := control.ParseSessionID(id)
	if err != nil {
		return "", "", fmt.Errorf("%w: %w", domain.ErrDesktopUnavailable, err)
	}
	dir := e.Opts.RuntimeDir
	if dir == "" {
		dir = os.Getenv("XDG_RUNTIME_DIR")
	}
	if dir == "" {
		return "", "", fmt.Errorf("%w: XDG_RUNTIME_DIR is not set", domain.ErrDesktopUnavailable)
	}
	return sid, dir, nil
}

// Open connects, checks the rights and the event kinds the guard needs,
// subscribes and reads the first state. It fails closed: anything missing is
// ErrDesktopUnavailable.
func (e Executors) Open(ctx context.Context, vision bool) (_ ports.Executor, err error) {
	sid, dir, err := e.target()
	if err != nil {
		return nil, err
	}
	opts := []control.Option{control.WithRuntimeDir(dir)}
	c, err := unixsock.Dial(ctx, string(sid), opts...)
	if err != nil {
		return nil, openError(ctx, sid, err)
	}
	defer func() {
		if err != nil {
			_ = c.Close()
		}
	}()
	hello := c.Hello()
	for _, cap := range []string{"read", "act"} {
		if !slices.Contains(hello.Caps, cap) {
			return nil, fmt.Errorf("%w: nefervox lacks %s: add it to /etc/neferwl/control-allow with read,act", domain.ErrDesktopUnavailable, cap)
		}
	}
	if !slices.Contains(hello.Events, "input") {
		// Without input events the guard cannot see the user take over.
		return nil, fmt.Errorf("%w: NeferWL v0.20.0 or later is required", domain.ErrDesktopUnavailable)
	}
	// No reconnection: a lost stream aborts the command.
	sub, err := unixsock.Subscribe(ctx, string(sid), append(opts, control.WithBackoff(100*time.Millisecond, time.Second, 0))...)
	if err != nil {
		return nil, openError(ctx, sid, err)
	}
	defer func() {
		if err != nil {
			_ = sub.Close()
		}
	}()
	first, err := firstState(ctx, sub)
	if err != nil {
		return nil, err
	}
	x := &executor{
		client: c, log: e.Opts.Log, highlighter: e.Opts.Highlighter, linger: e.Opts.Linger,
		guard: startGuard(sub, first),
	}
	if x.highlighter != nil || (vision && e.Opts.Capture != nil) {
		x.displayErr = checkDisplay(dir, sid, e.Opts.Display)
	}
	// Images of another or unknown display could show the wrong screen: no look.
	if vision && e.Opts.Capture != nil && x.displayErr == nil {
		x.looker = newLooker(e.Opts.Capture)
	}
	var note string
	if x.displayErr != nil {
		note = "highlight is unavailable: nefervox cannot confirm it runs on this session's Wayland display\n"
	}
	x.brief = brief(first.State, note)
	if x.log == nil {
		x.log = slog.New(slog.DiscardHandler)
	}
	return x, nil
}

// checkDisplay reports whether display is the Wayland display of session
// sid. Highlights and window images on another display would show or read
// the wrong screen, so a mismatch or an unknown session display is an error.
func checkDisplay(dir string, sid control.SessionID, display string) error {
	unavailable := fmt.Errorf("%w: nefervox must run on the Wayland display of session %q", domain.ErrActionFailed, sid)
	// NeferWL records each session's Wayland socket name next to its
	// control socket.
	data, err := os.ReadFile(filepath.Join(filepath.Dir(control.SocketPath(dir, sid)), "meta.json"))
	if err != nil {
		return unavailable
	}
	var meta struct {
		Wayland string `json:"wayland"`
	}
	if json.Unmarshal(data, &meta) != nil || meta.Wayland == "" || meta.Wayland != filepath.Base(meta.Wayland) {
		return unavailable
	}
	if display == "" {
		display = os.Getenv("WAYLAND_DISPLAY")
	}
	if display == "" {
		display = "wayland-0" // libwayland's default
	}
	if !filepath.IsAbs(display) {
		display = filepath.Join(dir, display)
	}
	if filepath.Clean(display) != filepath.Join(dir, meta.Wayland) {
		return unavailable
	}
	return nil
}

// firstState waits for the subscription's first reset.
func firstState(ctx context.Context, sub StateStream) (control.Event, error) {
	wait, cancel := context.WithTimeout(ctx, firstResetTimeout)
	defer cancel()
	ev, err := sub.Next(wait)
	if err != nil {
		if ctx.Err() != nil {
			return control.Event{}, ctx.Err()
		}
		return control.Event{}, fmt.Errorf("%w: no desktop state: %w", domain.ErrDesktopUnavailable, err)
	}
	switch ev.Kind {
	case control.EventReset:
		return ev, nil
	case control.EventLocked:
		return control.Event{}, domain.ErrDesktopLocked
	case control.EventEnd, control.EventDisconnected:
		return control.Event{}, fmt.Errorf("%w: desktop state stream: %w", domain.ErrSessionLost, ev.Err)
	default:
		return control.Event{}, fmt.Errorf("%w: desktop state stream starts with %s", domain.ErrDesktopUnavailable, ev.Kind)
	}
}

func openError(ctx context.Context, sid control.SessionID, err error) error {
	switch {
	case ctx.Err() != nil:
		return ctx.Err()
	case errors.Is(err, control.ErrSessionNotFound):
		return fmt.Errorf("%w: no control socket for session %q: set control.desktop = on in NeferWL", domain.ErrDesktopUnavailable, sid)
	case errors.Is(err, control.ErrForbidden):
		return fmt.Errorf("%w: nefervox may not follow the desktop: add it to /etc/neferwl/control-allow with read,act", domain.ErrDesktopUnavailable)
	default:
		return fmt.Errorf("%w: %w", domain.ErrDesktopUnavailable, err)
	}
}

// executor controls the desktop for one command. The guard owns the state
// subscription; the control client sends the gestures.
type executor struct {
	client      *control.Client
	guard       *guard
	log         *slog.Logger
	highlighter ports.Highlighter
	linger      time.Duration
	looker      *looker // nil without vision or capturer
	displayErr  error   // non-nil: the session's display is another or unknown; highlight and look are withheld
	brief       string

	mu       sync.Mutex
	kept     bool
	closed   bool
	closeErr error
}

func (x *executor) Brief() string { return x.brief }

// Vision is false without a looker: no vision, no capturer or another
// Wayland display.
func (x *executor) Vision() bool { return x.looker != nil }

// Pause and Resume let the user answer a confirmation without tripping
// the guard; see guard.pause.
func (x *executor) Pause()  { x.guard.pause() }
func (x *executor) Resume() { x.guard.resume() }

func (x *executor) Lost() <-chan struct{} { return x.guard.lost }

func (x *executor) LossErr() error { return x.guard.lossErr() }

// Keep leaves the current highlight on screen for the linger after Close.
func (x *executor) Keep(context.Context) (string, error) {
	x.mu.Lock()
	defer x.mu.Unlock()
	x.kept = true
	return "", nil
}

// Close ends the subscription and the control connection. It clears the
// highlight at once, or after the linger when Keep ran. It is idempotent.
func (x *executor) Close() error {
	x.mu.Lock()
	defer x.mu.Unlock()
	if x.closed {
		return x.closeErr
	}
	x.closed = true
	err := errors.Join(x.guard.close(), x.client.Close())
	switch {
	case x.highlighter == nil:
	case x.kept:
		linger := x.linger
		if linger <= 0 {
			linger = defaultLinger
		}
		x.highlighter.ClearAfter(linger)
	default:
		err = errors.Join(err, x.highlighter.Clear())
	}
	x.closeErr = err
	return err
}
