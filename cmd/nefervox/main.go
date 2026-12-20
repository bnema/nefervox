// Command nefervox is push-to-talk dictation for Wayland: the first call
// starts recording with an overlay, the second transcribes and types the
// text into the focused window.
//
//	nefervox [toggle]       start, or stop and transcribe
//	nefervox command        start a command; quick presses switch Desktop/Headless,
//	                        a press after a pause finishes it
//	nefervox agent TEXT     run a typed command in an isolated editor
//	nefervox agent --desktop TEXT
//	                        run a typed command on the desktop; asks on the
//	                        terminal before closing a window, and offers look
//	                        only when stdin and stdout are terminals
//	nefervox cancel         discard the running dictation or command
//	nefervox transcribe F   transcribe a WAV file and print the text
//	nefervox type TEXT      type TEXT into the focused window
//	nefervox login [P]      log in to provider P (default: the configured one)
//	nefervox logout P       forget provider P's credentials
//	nefervox providers      list providers and their login state
//	nefervox sessions [show ID|rm ID|rm --all [--yes]]
//	                       list, show, or delete saved command sessions
//	nefervox version        print the version
package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"syscall"
	"time"

	"bnema.dev/zerowrap"
	"github.com/rs/zerolog"

	"bnema.dev/nefervox/internal/adapters/aibridge"
	"bnema.dev/nefervox/internal/adapters/config"
	"bnema.dev/nefervox/internal/adapters/control"
	"bnema.dev/nefervox/internal/adapters/focus"
	"bnema.dev/nefervox/internal/adapters/headless"
	"bnema.dev/nefervox/internal/adapters/modestate"
	"bnema.dev/nefervox/internal/adapters/overlay/gui"
	"bnema.dev/nefervox/internal/adapters/planner"
	"bnema.dev/nefervox/internal/adapters/recorder"
	"bnema.dev/nefervox/internal/adapters/sessions"
	"bnema.dev/nefervox/internal/adapters/sink/clipboard"
	"bnema.dev/nefervox/internal/adapters/sink/vkbd"
	"bnema.dev/nefervox/internal/adapters/stt"
	"bnema.dev/nefervox/internal/core"
	"bnema.dev/nefervox/internal/domain"
	"bnema.dev/nefervox/internal/ports"
)

// version is set at build time with -ldflags "-X main.version=...".
var version = "dev"

var (
	errAgentUsage   = errors.New("usage: nefervox agent [--desktop] TEXT")
	errCommandUsage = errors.New("usage: nefervox command")
)

func main() {
	log := newLogger()
	if err := run(log, os.Args[1:]); err != nil {
		if !errors.Is(err, domain.ErrCanceled) {
			if isCommand(os.Args[1:]) && !errors.Is(err, errAgentUsage) && !errors.Is(err, errCommandUsage) {
				fmt.Fprintln(os.Stderr, "nefervox:", domain.CommandErrorMessage(err))
			} else {
				fmt.Fprintln(os.Stderr, "nefervox:", err)
			}
			os.Exit(1)
		}
	}
}

func isCommand(args []string) bool {
	return len(args) > 0 && (args[0] == "agent" || args[0] == "command")
}

// agentOptions are the per-caller choices of the command sink.
type agentOptions struct {
	// Confirm answers confirmations; nil declines them.
	Confirm ports.Confirmer
	// NoVision withholds look: the caller may not be the user at the screen.
	NoVision bool
}

// agentFactory builds the command sink.
type agentFactory func(cfg *config.Config, log zerowrap.Logger, opts agentOptions) ports.CommandSink

// lingerer is a command sink that can keep the process alive while a
// highlight is shown.
type lingerer interface {
	WaitHighlight(ctx context.Context) error
}

// agentSink is the real command sink: the agent plus the desktop resources.
type agentSink struct {
	*core.Agent
	*desktopResources
}

func run(log zerowrap.Logger, args []string) error {
	res := newDesktopResources()
	defer func() {
		if err := res.Close(); err != nil {
			log.Warn().Str("err", domain.ErrorClass(err)).Msg("desktop")
		}
	}()
	return runWithAgent(log, args, func(cfg *config.Config, log zerowrap.Logger, opts agentOptions) ports.CommandSink {
		return newAgentSink(cfg, log, res, opts)
	})
}

func newAgentSink(cfg *config.Config, log zerowrap.Logger, res *desktopResources, opts agentOptions) agentSink {
	a := newAgent(cfg, log, res)
	a.Confirm = opts.Confirm
	if opts.NoVision {
		a.Planner = textOnlyPlanner{a.Planner}
	}
	return agentSink{a, res}
}

func runWithAgent(log zerowrap.Logger, args []string, agent agentFactory) error {
	err := dispatch(&log, args, agent)
	if err != nil && !errors.Is(err, domain.ErrCanceled) {
		logError(log, log.Error(), "cli", err).Msg("nefervox")
	}
	return err
}

// logError attaches only the error class to ev. Raw text gets its own debug event.
func logError(log zerowrap.Logger, ev *zerolog.Event, component string, err error) *zerolog.Event {
	class := domain.ErrorClass(err)
	if err != nil {
		log.Debug().Str("component", component).Str("err", class).Str("err_text", err.Error()).Msg("error detail")
	}
	return ev.Str("component", component).Str("err", class)
}

// dispatch runs the command in args. Once the config is loaded it lowers
// *logp to its log-level, so the caller's error line uses it too.
func dispatch(logp *zerowrap.Logger, args []string, agent agentFactory) error {
	log := *logp
	cmd := "toggle"
	if len(args) > 0 {
		cmd = args[0]
	}
	if cmd == "version" {
		fmt.Println(version)
		return nil
	}
	cfg, warns, err := config.Load()
	if err != nil {
		return fmt.Errorf("config: %w", err)
	}
	if cfg.LogLevel == "debug" {
		logp.Logger = logp.Level(zerolog.DebugLevel)
		log = *logp
	}
	for _, w := range warns {
		log.Warn().Int("line", w.Line).Str("key", w.Key).Str("msg", w.Msg).Msg("config")
	}
	paths := control.DefaultPaths()
	switch cmd {
	case "toggle":
		return toggle(log, cfg, paths, core.KindDictation, agent)
	case "command":
		if len(args) > 1 {
			return errCommandUsage
		}
		return toggle(log, cfg, paths, core.KindCommand, agent)
	case "agent":
		mode, text, err := parseAgentArgs(args[1:])
		if err != nil {
			return err
		}
		var opts agentOptions
		if mode == domain.ModeDesktop {
			// Window images reach the model and its summary reaches stdout:
			// only a user at a terminal may let the agent look.
			opts = agentOptions{Confirm: newTTYConfirmer(), NoVision: !stdioIsTerminal()}
		}
		ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
		defer stop()
		sink := agent(cfg, log, opts)
		res, err := agentCommand{sink: sink, provider: cfg.AgentProvider()}.Submit(ctx, mode, domain.Normalize(text))
		if err != nil {
			return err
		}
		if err := json.NewEncoder(os.Stdout).Encode(struct {
			Summary  string `json:"summary"`
			Artifact string `json:"artifact"`
		}{Summary: res.Summary, Artifact: res.Artifact}); err != nil {
			return err
		}
		// Keep the highlight visible for its linger; Ctrl+C ends it early.
		if l, ok := sink.(lingerer); ok && mode == domain.ModeDesktop {
			_ = l.WaitHighlight(ctx)
		}
		return nil
	case "cancel":
		if err := control.Send(paths, domain.CommandCancel); err != nil && !errors.Is(err, control.ErrNotRunning) {
			return err
		}
		return nil
	case "transcribe":
		if len(args) < 2 {
			return errors.New("usage: nefervox transcribe FILE.wav")
		}
		return transcribeFile(log, cfg, args[1])
	case "type":
		if len(args) < 2 {
			return errors.New("usage: nefervox type TEXT")
		}
		return typer(cfg).Insert(context.Background(), domain.Normalize(args[1]))
	case "login":
		name := cfg.Provider
		if len(args) > 1 {
			name = args[1]
		}
		p, err := stt.Lookup(name)
		if err != nil {
			return err
		}
		ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
		defer stop()
		return p.Login(deps(cfg, log)).Login(ctx)
	case "logout":
		if len(args) < 2 {
			return errors.New("usage: nefervox logout PROVIDER")
		}
		if _, err := stt.Lookup(args[1]); err != nil {
			return err
		}
		return fileStore().Delete(args[1])
	case "sessions":
		return runSessions(log, cfg.Agent.SessionRetention, args[1:], os.Stdin, os.Stdout, os.Stderr)
	case "providers":
		return listProviders(cfg)
	case "-h", "--help", "help":
		fmt.Println("usage: nefervox [toggle|command|agent [--desktop] TEXT|cancel|login [PROVIDER]|logout PROVIDER|providers|sessions [show ID|rm ID|rm --all [--yes]]|transcribe FILE.wav|type TEXT|version]")
		return nil
	}
	return fmt.Errorf("unknown command %q", cmd)
}

// toggle starts a dictation (or a command), or stops the running dictation.
// With kind command, a call while an instance runs is one more press of the
// command shortcut.
func toggle(log zerowrap.Logger, cfg *config.Config, paths control.Paths, kind core.Kind, agent agentFactory) error {
	press := domain.CommandToggle
	if kind == core.KindCommand {
		press = domain.CommandPress
	}
	srv, first, err := control.Listen(paths)
	if err != nil {
		return err
	}
	start := time.Now() // the first press, before provider and recorder startup
	if !first {
		err := control.Send(paths, press)
		if !errors.Is(err, control.ErrNotRunning) {
			return err
		}
		// The running instance was exiting: start a new dictation or command.
		if srv, first, err = control.Listen(paths); err != nil {
			return err
		}
		start = time.Now()
		if !first {
			return control.Send(paths, press)
		}
	}
	defer srv.Close()

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	newOverlay := func() *gui.Overlay { return gui.Start(gui.Options{Top: cfg.Position == "top", Log: log}) }
	logOverlay := func(overlay *gui.Overlay) {
		if oerr := overlay.Err(); oerr != nil {
			logError(log, log.Warn(), "overlay", oerr).Msg("overlay")
		}
	}
	return runSessionLoop(ctx, kind, start, func(kind core.Kind, start time.Time) (*domain.Press, error) {
		overlay := newOverlay()
		defer logOverlay(overlay)
		return runVoiceAttempt(ctx, log, cfg, srv.Commands(), kind, overlay,
			func() (ports.Transcriber, error) { return transcriber(cfg, log) },
			func(tr ports.Transcriber) *core.Session {
				return newVoiceSession(cfg, log, kind, start, agent, tr, overlay)
			})
	})
}

func runVoiceAttempt(ctx context.Context, log zerowrap.Logger, cfg *config.Config, cmds <-chan domain.Press, kind core.Kind, overlay ports.Overlay, initTranscriber func() (ports.Transcriber, error), build func(ports.Transcriber) *core.Session) (*domain.Press, error) {
	// Fail early on a bad provider or a missing login, before opening the microphone.
	tr, err := initTranscriber()
	if err != nil {
		msg := err.Error()
		if kind == core.KindCommand {
			err = domain.WithCommandLoginProvider(err, cfg.Provider)
			msg = domain.CommandErrorMessage(err)
		}
		overlay.Show(domain.View{Phase: domain.PhaseError, Message: msg})
		next := core.WaitOverlayDrain(ctx, overlay, cmds, time.Time{})
		_ = overlay.Close()
		return next, err
	}
	s := build(tr)
	what := "dictation"
	if kind == core.KindCommand {
		what = "command"
	}
	err = runSession(ctx, log, cfg, s, cmds, what)
	return s.NextPress(), err
}

func runSessionLoop(ctx context.Context, kind core.Kind, start time.Time, attempt func(core.Kind, time.Time) (*domain.Press, error)) error {
	var err error
	for ctx.Err() == nil {
		var next *domain.Press
		next, err = attempt(kind, start)
		if next == nil {
			break
		}
		switch next.Cmd {
		case domain.CommandPress:
			kind = core.KindCommand
		case domain.CommandToggle:
			kind = core.KindDictation
		default:
			return err
		}
		start = next.At
	}
	return err
}

func newVoiceSession(cfg *config.Config, log zerowrap.Logger, kind core.Kind, start time.Time, agent agentFactory, tr ports.Transcriber, overlay ports.Overlay) *core.Session {
	var sink, fallback ports.TextSink = typer(cfg), clipboard.Sink{}
	if cfg.Output == "clipboard" {
		sink, fallback = clipboard.Sink{}, nil
	}
	s := &core.Session{
		Start:         start,
		Recorder:      recorder.PWRecord{Command: cfg.Recorder, MaxDuration: cfg.MaxDuration},
		Transcriber:   tr,
		Sink:          sink,
		Fallback:      fallback,
		Overlay:       overlay,
		Language:      cfg.Language,
		Timeout:       cfg.Timeout,
		TrailingSpace: cfg.TrailingSpace,
		Log:           log,
	}
	if kind == core.KindCommand {
		// A command never types: no sink, streaming or live typing.
		mode := domain.DefaultCommandMode
		if modes, perr := modestate.New(); perr != nil {
			// No safe place to keep the mode: run without saving it.
			log.Warn().Str("err", domain.ErrorClass(perr)).Msg("command mode")
		} else {
			var lerr error
			if mode, lerr = modes.Load(); lerr != nil {
				log.Warn().Str("err", domain.ErrorClass(lerr)).Msg("command mode")
			}
			s.Modes = modes
		}
		s.Sink, s.Fallback = nil, nil
		s.Kind, s.Mode, s.Window = core.KindCommand, mode, cfg.CommandWindow()
		s.SpeechProvider = cfg.Provider
		s.DesktopHighlight = cfg.Agent.Highlight
		s.ConfirmTimeout = cfg.Agent.ConfirmTimeout
		s.Command = agentCommand{sink: agent(cfg, log, agentOptions{Confirm: s}), provider: cfg.AgentProvider()}
		return s
	}
	s.Streamer, _ = tr.(ports.StreamTranscriber)
	if cfg.Live && cfg.Output == "type" && s.Streamer != nil {
		live := typer(cfg)
		s.Live, s.TypeDelay = live, live.Delay
		s.Focus = focus.Watcher{}
	}
	return s
}

// agentCommand identifies which login to refresh for an agent failure.
type agentCommand struct {
	sink     ports.CommandSink
	provider string
}

func (a agentCommand) Submit(ctx context.Context, mode domain.CommandMode, text string) (domain.CommandResult, error) {
	res, err := a.sink.Submit(ctx, mode, text)
	return res, domain.WithCommandLoginProvider(err, a.provider)
}

func newAgent(cfg *config.Config, log zerowrap.Logger, res *desktopResources) *core.Agent {
	p, err := planner.New(planner.Config{
		Provider: cfg.AgentProvider(), Model: cfg.AgentModel(), Store: fileStore(), Log: log,
	})
	if err != nil {
		panic(err) // AgentProvider resolves to one of the two supported providers.
	}
	modePath, pathErr := modestate.DefaultPath()
	var resultDir string
	var sessionStore ports.SessionStore
	sessionErr := pathErr
	if pathErr == nil {
		stateDir := filepath.Dir(modePath)
		resultDir = filepath.Join(stateDir, "results")
		store, err := sessions.New(filepath.Join(stateDir, "sessions"), log)
		sessionErr = err
		if err == nil {
			sessionStore = store
		}
	}
	if sessionErr != nil {
		log.Warn().Str("component", "sessions").Str("err_class", domain.ErrorClass(sessionErr)).Msg("session recording disabled")
	}
	return &core.Agent{
		Planner: p,
		Modes: map[domain.CommandMode]ports.Executors{
			domain.ModeHeadless: headless.Executors{Opts: headless.Options{
				ResultDir: resultDir, ResultDirErr: pathErr, Size: "1024x640",
				TTL: cfg.Agent.HeadlessTimeout + 30*time.Second,
			}},
			domain.ModeDesktop: res.executors(*cfg, log),
		},
		Timeouts: map[domain.CommandMode]time.Duration{
			domain.ModeDesktop:  cfg.Agent.DesktopTimeout,
			domain.ModeHeadless: cfg.Agent.HeadlessTimeout,
		},
		Sessions:         sessionStore,
		SessionGap:       cfg.Agent.SessionGap,
		SessionRetention: cfg.Agent.SessionRetention,
		Log:              log,
		Provider:         cfg.AgentProvider(),
		Model:            cfg.AgentModel(),
	}
}

// runSession runs s until it ends and logs its stats; text only at debug
// level.
func runSession(ctx context.Context, log zerowrap.Logger, cfg *config.Config, s *core.Session, cmds <-chan domain.Press, what string) error {
	start := time.Now()
	err := s.Run(ctx, cmds)
	st := s.Stats()
	// Durations keep their time.Duration text (e.g. 1.234s), as before.
	logError(log, log.Info(), "session", err).Str("provider", cfg.Provider).Stringer("took", time.Since(start).Round(time.Millisecond)).
		Str("source", st.Source).Str("fallback", st.Fallback).
		Stringer("first_text", st.FirstText.Round(time.Millisecond)).Stringer("stop_to_final", st.StopToFinal.Round(time.Millisecond)).
		Int("skipped", st.Skipped).Int("max_backspaces", st.MaxBackspaces).Int("interim_backspaces_total", st.InterimBackspaces).
		Int("typed_runes", st.TypedRunes).Int("final_runes", st.FinalRunes).Int("prefix_runes", st.PrefixRunes).Int("suffix_runes", st.SuffixRunes).
		Int("final_backspaces", st.FinalBackspaces).Int("final_insert_runes", st.FinalInsertRunes).Msg(what)
	return err
}

func transcribeFile(log zerowrap.Logger, cfg *config.Config, path string) error {
	data, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	tr, err := transcriber(cfg, log)
	if err != nil {
		return err
	}
	audio := domain.Audio{Data: data, Filename: filepath.Base(path), MIMEType: "audio/wav"}
	ctx, cancel := context.WithTimeout(context.Background(), core.TranscriptionTimeout(cfg.Timeout, audio))
	defer cancel()
	text, err := tr.Transcribe(ctx, audio, cfg.Language)
	if err != nil {
		return err
	}
	fmt.Println(domain.Normalize(text))
	return nil
}

func typer(cfg *config.Config) vkbd.Sink {
	return vkbd.Sink{Delay: cfg.TypeDelay, Natural: cfg.Typing == "natural", MaxDuration: cfg.TypingMax}
}

// fileStore is the auth.json store, shared by every provider.
func fileStore() ports.CredentialStore {
	return &aibridge.CredentialStore{Inner: aibridge.NewFileStore(aibridge.DefaultPath())}
}

func deps(cfg *config.Config, log zerowrap.Logger) stt.Deps {
	return stt.Deps{Config: cfg, Store: fileStore(), In: os.Stdin, Out: os.Stderr, OpenBrowser: openBrowser, Log: log}
}

func transcriber(cfg *config.Config, log zerowrap.Logger) (ports.Transcriber, error) {
	p, err := stt.Lookup(cfg.Provider)
	if err != nil {
		return nil, err
	}
	return p.New(deps(cfg, log))
}

func listProviders(cfg *config.Config) error {
	store := fileStore()
	for _, n := range stt.Names() {
		state := "not logged in"
		if _, err := store.Get(n); err == nil {
			state = "logged in"
		} else if !errors.Is(err, domain.ErrNotLoggedIn) {
			return err
		}
		mark := " "
		if n == cfg.Provider {
			mark = "*"
		}
		fmt.Printf("%s %-8s %-28s %s\n", mark, n, stt.Providers[n].LoginKind, state)
	}
	return nil
}

// openBrowser starts xdg-open and reaps it in the background.
func openBrowser(url string) error {
	cmd := exec.Command("xdg-open", url)
	if err := cmd.Start(); err != nil {
		return err
	}
	go func() { _ = cmd.Wait() }()
	return nil
}

// newLogger writes to $XDG_STATE_HOME/nefervox/nefervox.log: the compositor
// spawns nefervox without a terminal. At the default info level, log lines
// carry counters and error types, never transcripts, window titles or error
// text; the one exception is the provider's token-refresh warning (from
// libnefer's oauth.Source), which names the HTTP failure. log-level = debug
// (applied by dispatch once the config is loaded) adds transcripts, tool
// arguments and results, and full error text. The file is created with mode
// 0600. Several
// short-lived processes append to the same file, so it is opened with
// O_APPEND and never rotated.
func newLogger() zerowrap.Logger {
	dir := os.Getenv("XDG_STATE_HOME")
	if dir == "" {
		home, _ := os.UserHomeDir()
		dir = filepath.Join(home, ".local", "state")
	}
	dir = filepath.Join(dir, "nefervox")
	if err := os.MkdirAll(dir, 0o700); err == nil {
		if f, err := os.OpenFile(filepath.Join(dir, "nefervox.log"), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600); err == nil {
			return loggerTo(f)
		}
	}
	return loggerTo(os.Stderr)
}

// loggerTo logs at info level to w as one uncolored "time LEVEL message
// key=value ..." line per entry. zerowrap's console format always colors, so
// the uncolored console writer is passed as the output of the json format,
// which writes through it unchanged.
func loggerTo(w io.Writer) zerowrap.Logger {
	return zerowrap.New(zerowrap.Config{
		Level:  "info",
		Format: "json",
		Output: zerolog.ConsoleWriter{Out: w, NoColor: true, TimeFormat: time.RFC3339},
	})
}
