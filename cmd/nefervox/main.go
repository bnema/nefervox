// Command nefervox is push-to-talk dictation for Wayland: the first call
// starts recording with an overlay, the second transcribes and types the
// text into the focused window.
//
//	nefervox [toggle]       start, or stop and transcribe
//	nefervox cancel         discard the running dictation
//	nefervox transcribe F   transcribe a WAV file and print the text
//	nefervox type TEXT      type TEXT into the focused window
//	nefervox providers      list speech-to-text providers
package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"os/signal"
	"path/filepath"
	"syscall"
	"time"

	"bnema.dev/nefervox/internal/adapters/config"
	"bnema.dev/nefervox/internal/adapters/control"
	"bnema.dev/nefervox/internal/adapters/overlay/gui"
	"bnema.dev/nefervox/internal/adapters/recorder"
	"bnema.dev/nefervox/internal/adapters/sink/clipboard"
	"bnema.dev/nefervox/internal/adapters/sink/vkbd"
	"bnema.dev/nefervox/internal/adapters/stt"
	"bnema.dev/nefervox/internal/core"
	"bnema.dev/nefervox/internal/domain"
	"bnema.dev/nefervox/internal/ports"
)

func main() {
	log := newLogger()
	if err := run(log, os.Args[1:]); err != nil {
		if !errors.Is(err, domain.ErrCanceled) {
			log.Error("nefervox", "err", err)
			fmt.Fprintln(os.Stderr, "nefervox:", err)
			os.Exit(1)
		}
	}
}

func run(log *slog.Logger, args []string) error {
	cmd := "toggle"
	if len(args) > 0 {
		cmd = args[0]
	}
	cfg, warns, err := config.Load()
	if err != nil {
		return fmt.Errorf("config: %w", err)
	}
	for _, w := range warns {
		log.Warn("config", "line", w.Line, "key", w.Key, "msg", w.Msg)
	}
	paths := control.DefaultPaths()
	switch cmd {
	case "toggle":
		return toggle(log, cfg, paths)
	case "cancel":
		if err := control.Send(paths, domain.CommandCancel); err != nil && !errors.Is(err, control.ErrNotRunning) {
			return err
		}
		return nil
	case "transcribe":
		if len(args) < 2 {
			return errors.New("usage: nefervox transcribe FILE.wav")
		}
		return transcribeFile(cfg, args[1])
	case "type":
		if len(args) < 2 {
			return errors.New("usage: nefervox type TEXT")
		}
		return vkbd.Sink{Delay: cfg.TypeDelay}.Insert(context.Background(), domain.Normalize(args[1]))
	case "providers":
		for _, n := range stt.Names() {
			fmt.Println(n)
		}
		return nil
	case "-h", "--help", "help":
		fmt.Println("usage: nefervox [toggle|cancel|transcribe FILE.wav|type TEXT|providers]")
		return nil
	}
	return fmt.Errorf("unknown command %q", cmd)
}

// toggle starts a dictation, or stops the running one.
func toggle(log *slog.Logger, cfg *config.Config, paths control.Paths) error {
	srv, first, err := control.Listen(paths)
	if err != nil {
		return err
	}
	if !first {
		return control.Send(paths, domain.CommandToggle)
	}
	defer srv.Close()

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	// Fail early on a bad provider, before the microphone opens.
	tr, err := stt.New(cfg.Provider, cfg)
	if err != nil {
		return err
	}
	var sink, fallback ports.TextSink = vkbd.Sink{Delay: cfg.TypeDelay}, clipboard.Sink{}
	if cfg.Output == "clipboard" {
		sink, fallback = clipboard.Sink{}, nil
	}
	overlay := gui.Start(gui.Options{Top: cfg.Position == "top"})
	s := &core.Session{
		Recorder:    recorder.PWRecord{Command: cfg.Recorder, MaxDuration: cfg.MaxSeconds},
		Transcriber: tr,
		Sink:        sink,
		Fallback:    fallback,
		Overlay:     overlay,
		Language:    cfg.Language,
		Timeout:     cfg.Timeout,
		ErrorLinger: 2500 * time.Millisecond,
	}
	start := time.Now()
	err = s.Run(ctx, srv.Commands())
	log.Info("dictation", "provider", cfg.Provider, "took", time.Since(start).Round(time.Millisecond), "err", err)
	if oerr := overlay.Err(); oerr != nil {
		log.Warn("overlay", "err", oerr)
	}
	return err
}

func transcribeFile(cfg *config.Config, path string) error {
	data, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	tr, err := stt.New(cfg.Provider, cfg)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(context.Background(), cfg.Timeout)
	defer cancel()
	text, err := tr.Transcribe(ctx, domain.Audio{Data: data, Filename: filepath.Base(path), MIMEType: "audio/wav"}, cfg.Language)
	if err != nil {
		return err
	}
	fmt.Println(domain.Normalize(text))
	return nil
}

// newLogger writes to $XDG_STATE_HOME/nefervox/nefervox.log: the compositor
// spawns nefervox without a terminal. Transcripts are never logged.
func newLogger() *slog.Logger {
	dir := os.Getenv("XDG_STATE_HOME")
	if dir == "" {
		home, _ := os.UserHomeDir()
		dir = filepath.Join(home, ".local", "state")
	}
	dir = filepath.Join(dir, "nefervox")
	if err := os.MkdirAll(dir, 0o700); err == nil {
		if f, err := os.OpenFile(filepath.Join(dir, "nefervox.log"), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600); err == nil {
			return slog.New(slog.NewTextHandler(f, nil))
		}
	}
	return slog.New(slog.NewTextHandler(os.Stderr, nil))
}
