package main

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"

	"bnema.dev/zerowrap"

	"bnema.dev/nefervox/internal/adapters/apps"
	"bnema.dev/nefervox/internal/adapters/config"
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

func (r *desktopResources) executors(cfg config.Config, log zerowrap.Logger) desktop.Executors {
	return desktop.Executors{Opts: desktop.Options{
		CredentialEnv: cfg.OpenAI.APIKeyEnv,
		NeferWL:       desktop.NeferWLOptions{SessionID: string(cfg.Agent.DesktopSession), RuntimeDir: os.Getenv("XDG_RUNTIME_DIR")},
		Display:       r.display,
		Hands:         cfg.Agent.Hands,
		Apps:          appOptions(os.Getenv, cfg.Agent.LaunchTerminals, log),
		Highlighter:   r.highlighter,
		Linger:        cfg.Agent.Highlight,
		Capture:       r.capture,
		Log:           log,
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

// appOptions resolves XDG defaults without reading any catalog directories.
func appOptions(env func(string) string, terminals bool, log zerowrap.Logger) apps.Options {
	dataHome := env("XDG_DATA_HOME")
	if !filepath.IsAbs(dataHome) {
		dataHome = ""
		if home := env("HOME"); filepath.IsAbs(home) {
			dataHome = filepath.Join(home, ".local", "share")
		}
	}
	var dirs []string
	if dataHome != "" {
		dirs = append(dirs, dataHome)
	}
	dataDirs := env("XDG_DATA_DIRS")
	if dataDirs == "" {
		dataDirs = "/usr/local/share:/usr/share"
	}
	for dir := range strings.SplitSeq(dataDirs, ":") {
		if filepath.IsAbs(dir) {
			dirs = append(dirs, dir)
		}
	}
	var locale string
	for _, key := range []string{"LC_ALL", "LC_MESSAGES", "LANG"} {
		if locale = env(key); locale != "" {
			break
		}
	}
	return apps.Options{DataDirs: dirs, Locale: locale, Desktop: env("XDG_CURRENT_DESKTOP"), Path: env("PATH"), AllowTerminals: terminals, Log: log}
}
