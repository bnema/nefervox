// Package desktop drives the visible desktop over standard Wayland protocols.
package desktop

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"bnema.dev/libnefer/control"
	"bnema.dev/libnefer/control/unixsock"
	"bnema.dev/zerowrap"

	"bnema.dev/nefervox/internal/adapters/apps"
	"bnema.dev/nefervox/internal/domain"
	"bnema.dev/nefervox/internal/ports"
)

const defaultLinger = 6 * time.Second
const limitedTakeover = "takeover detection is limited to focus changes\n"

// NeferWLOptions locates the optional input subscription, not the Wayland display.
type NeferWLOptions struct{ SessionID, RuntimeDir string }

type appSpawner interface {
	Spawn(apps.Entry, string) (int, error)
}

type Options struct {
	CredentialEnv string       // configured credential name to exclude from app children
	Apps          apps.Options // catalog settings; no implicit environment defaults
	Hands         string       // off, confirm (default), or yolo
	Display       string       // required: absolute socket path or name in XDG_RUNTIME_DIR
	NeferWL       NeferWLOptions
	Capture       outputCapturer // optional; caller owns its lifetime
	Highlighter   ports.Highlighter
	Linger        time.Duration
	Log           zerowrap.Logger
}

type Executors struct{ Opts Options }

var _ ports.Executors = Executors{}
var _ ports.LaunchExecutor = (*executor)(nil)
var _ desktopClient = (*wlClient)(nil)

type desktopClient interface {
	desktopView
	Activate(context.Context, uint64) error
	Close(context.Context, uint64) error
	SetFullscreen(context.Context, uint64, bool) error
	ActivateWorkspace(context.Context, string, int) error
	Shutdown() error
}

func (e Executors) Tools() domain.ToolSet {
	switch e.Opts.Hands {
	case "off":
		return domain.DesktopToolsFor(domain.HandsOff)
	case "yolo":
		return domain.DesktopToolsFor(domain.HandsYolo)
	default:
		return domain.DesktopToolsFor(domain.HandsConfirm)
	}
}

func (e Executors) Check() error {
	path := e.Opts.Display
	if path != "" && !filepath.IsAbs(path) {
		if dir := os.Getenv("XDG_RUNTIME_DIR"); dir != "" {
			path = filepath.Join(dir, path)
		} else {
			path = ""
		}
	}
	if path != "" {
		if info, err := os.Stat(path); err == nil && info.Mode()&os.ModeSocket != 0 {
			return nil
		}
	}
	return fmt.Errorf("%w: no Wayland display", domain.ErrDesktopUnavailable)
}

func (e Executors) Open(ctx context.Context, vision bool) (ports.Executor, error) {
	if err := e.Check(); err != nil {
		return nil, err
	}
	log := e.Opts.Log.WithField(zerowrap.FieldComponent, "desktop")
	c, err := newWLClient(ctx, e.Opts.Display, log)
	if err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		if errors.Is(err, errForeignToplevelUnavailable) {
			return nil, fmt.Errorf("%w; on NeferWL grant windows permission: sudo neferwl permission add -- <nefervox path> read,capture,windows", err)
		}
		return nil, err
	}
	return e.attach(ctx, c, log, vision)
}

// attach follows the NeferWL input stream, if any, and builds the executor
// on the connected client. On failure it shuts the client down.
func (e Executors) attach(ctx context.Context, c desktopClient, log zerowrap.Logger, vision bool) (ports.Executor, error) {
	src, err := e.Opts.NeferWL.subscribe(ctx)
	if err != nil {
		log.Warn().Err(err).Msg("takeover detection is limited to focus changes")
	}
	fail := func(err error) (ports.Executor, error) {
		if src != nil {
			err = errors.Join(err, src.Close())
		}
		return nil, errors.Join(err, c.Shutdown())
	}
	if ctx.Err() != nil {
		return fail(ctx.Err())
	}
	tagged := false
	if src != nil {
		// Guessing would either miss the user's input during our gestures
		// or stop on our own: without the hello, refuse to start.
		if tagged, err = e.Opts.NeferWL.tagsVirtualInput(ctx); err != nil {
			if ctx.Err() != nil {
				return fail(ctx.Err())
			}
			return fail(fmt.Errorf("%w: cannot read NeferWL control capabilities: %w", domain.ErrDesktopUnavailable, err))
		}
		if err := awaitInputReady(ctx, src); err != nil {
			return fail(err)
		}
	}
	return newExecutor(c, src, tagged, e.Opts, vision), nil
}

const inputReadyTimeout = 2 * time.Second

// awaitInputReady waits for the first reset of a new input subscription so
// that a locked or ended session fails Open instead of the first action.
// Other events before the reset are skipped. A silent stream fails after
// inputReadyTimeout.
func awaitInputReady(ctx context.Context, src InputStream) error {
	waitCtx, cancel := context.WithTimeout(ctx, inputReadyTimeout)
	defer cancel()
	for {
		ev, err := src.Next(waitCtx)
		switch {
		case ctx.Err() != nil:
			return ctx.Err()
		case err != nil:
			return sessionLoss("desktop input stream", err)
		}
		switch ev.Kind {
		case control.EventReset:
			return nil
		case control.EventLocked:
			return domain.ErrDesktopLocked
		case control.EventEnd, control.EventDisconnected:
			return sessionLoss("desktop input stream", ev.Err)
		}
	}
}

func (o NeferWLOptions) id() string {
	if o.SessionID == "" {
		return "desktop"
	}
	return o.SessionID
}

// tagsVirtualInput reads whether the server marks input from Wayland virtual
// devices, from the hello of a short control connection that sends nothing
// else. Older servers do not advertise it: their plain input events include
// the agent's own virtual keyboard and pointer.
func (o NeferWLOptions) tagsVirtualInput(ctx context.Context) (bool, error) {
	ctx, cancel := context.WithTimeout(ctx, inputReadyTimeout)
	defer cancel()
	c, err := unixsock.Dial(ctx, o.id(), control.WithRuntimeDir(o.RuntimeDir))
	if err != nil {
		return false, err
	}
	tagged := c.Hello().TagsVirtualInput()
	return tagged, c.Close()
}

func (o NeferWLOptions) subscribe(ctx context.Context) (InputStream, error) {
	if o.RuntimeDir == "" {
		return nil, nil
	}
	id := o.id()
	sid, err := control.ParseSessionID(id)
	if err != nil {
		return nil, err
	}
	if _, err = os.Stat(control.SocketPath(o.RuntimeDir, sid)); errors.Is(err, os.ErrNotExist) {
		return nil, nil
	} else if err != nil {
		return nil, err
	}
	sub, err := unixsock.Subscribe(ctx, id, control.WithRuntimeDir(o.RuntimeDir), control.WithBackoff(100*time.Millisecond, time.Second, 0))
	if err != nil {
		return nil, err
	}
	return sub, nil
}

// newExecutor starts the guard on src; tagged reports whether src marks
// virtual input (see watchGuard.inputLocked).
func newExecutor(c desktopClient, src InputStream, tagged bool, opts Options, vision bool) *executor {
	log := opts.Log.WithField(zerowrap.FieldComponent, "desktop")
	x := &executor{client: c, guard: startWatchGuard(c, src, tagged, log), log: log, highlighter: opts.Highlighter, linger: opts.Linger, handMode: opts.Hands}
	x.spawner, x.display = apps.Spawner{Log: opts.Log, CredentialEnv: opts.CredentialEnv}, opts.Display
	if vision && opts.Capture != nil {
		x.looker = newOutputLooker(opts.Capture)
		if opts.Hands != "off" {
			x.hands = &hands{display: opts.Display}
		}
	}
	note := ""
	if src == nil {
		note = limitedTakeover
	}
	x.brief = brief(c.Snapshot(), note)
	if opts.Hands != "off" {
		var menu strings.Builder
		menu.WriteString("Apps you can launch:\n")
		x.catalog = make(map[string]apps.Entry)
		for _, entry := range apps.Scan(opts.Apps) {
			x.catalog[entry.ID] = entry
			fmt.Fprintf(&menu, "%s: %s\n", entry.ID, entry.Name)
		}
		x.brief += menu.String()
	}
	return x
}

type executor struct {
	client         desktopClient
	guard          *watchGuard
	log            zerowrap.Logger
	highlighter    ports.Highlighter
	linger         time.Duration
	looker         *outputLooker
	hands          *hands
	handMode       string
	authMu         sync.Mutex
	launchGrant    launchGrant     // protected by authMu
	prompted       handTarget      // protected by authMu
	grantedScreens map[string]bool // protected by authMu
	brief          string
	catalog        map[string]apps.Entry
	spawner        appSpawner
	display        string
	mu             sync.Mutex
	kept, closed   bool
	closeErr       error
}

func (x *executor) HasApp(id string) bool {
	_, ok := x.catalog[id]
	return ok
}

func (x *executor) Brief() string { return x.brief }

// Vision reports whether this executor can capture screens.
func (x *executor) Vision() bool { return x.looker != nil }

// Pause and Resume let the user answer a confirmation without tripping
// the guard; see guard.pause.
func (x *executor) Pause()  { x.guard.pause() }
func (x *executor) Resume() { x.guard.resume() }

func (x *executor) Lost() <-chan struct{} { return x.guard.Lost() }

func (x *executor) LossErr() error { return x.guard.LossErr() }

// Keep leaves the current highlight on screen for the linger after Close.
func (x *executor) Keep(context.Context) (string, error) {
	x.mu.Lock()
	defer x.mu.Unlock()
	x.kept = true
	return "", nil
}

// Close ends the subscription and the Wayland connection. It clears the
// highlight at once, or after the linger when Keep ran. It is idempotent.
func (x *executor) Close() error {
	x.mu.Lock()
	defer x.mu.Unlock()
	if x.closed {
		return x.closeErr
	}
	x.closed = true
	err := errors.Join(x.guard.close(), x.client.Shutdown())
	if x.hands != nil {
		err = errors.Join(err, x.hands.close())
	}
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
