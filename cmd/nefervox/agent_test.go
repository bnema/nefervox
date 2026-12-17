package main

import (
	"bytes"
	"context"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"

	"bnema.dev/nefervox/internal/adapters/config"
	"bnema.dev/nefervox/internal/adapters/desktop"
	"bnema.dev/nefervox/internal/adapters/headless"
	"bnema.dev/nefervox/internal/core"
	"bnema.dev/nefervox/internal/domain"
	portsmocks "bnema.dev/nefervox/internal/mocks/ports"
	"bnema.dev/nefervox/internal/ports"
)

func TestAgentUsage(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	require.ErrorContains(t, run(slog.New(slog.DiscardHandler), []string{"agent"}), "usage: nefervox agent [--desktop] TEXT")
}

func TestCommandFailureLogPrivacy(t *testing.T) {
	const marker = "SECRET-MARKER-42"
	failure := fmt.Errorf("%w: %s", domain.ErrUnauthorized, marker)
	for _, mode := range []string{"agent", "voice", "speech"} {
		t.Run(mode, func(t *testing.T) {
			dir := t.TempDir()
			t.Setenv("XDG_CONFIG_HOME", dir)
			path := filepath.Join(dir, "nefervox", "config")
			require.NoError(t, os.MkdirAll(filepath.Dir(path), 0700))
			require.NoError(t, os.WriteFile(path, []byte("provider = chatgpt\nagent.provider = anthropic\n"), 0600))
			var logs bytes.Buffer
			log := slog.New(slog.NewTextHandler(&logs, nil))
			planner := portsmocks.NewMockPlanner(t)
			if mode != "speech" {
				planner.EXPECT().Check().Return(false, failure).Once()
			}
			want := "Provider login required: run nefervox login anthropic"
			if mode == "speech" {
				want = "Provider login required: run nefervox login chatgpt"
			}
			agent := &core.Agent{Planner: planner, Log: log, Modes: map[domain.CommandMode]ports.Executors{domain.ModeHeadless: portsmocks.NewMockExecutors(t)}}
			var err error
			if mode == "agent" {
				err = runWithAgent(log, []string{"agent", "note"}, func(*config.Config, *slog.Logger, agentOptions) ports.CommandSink { return agent })
				require.Contains(t, logs.String(), "msg=nefervox")
			} else {
				rec := portsmocks.NewMockRecording(t)
				recorder := portsmocks.NewMockRecorder(t)
				stt := portsmocks.NewMockTranscriber(t)
				overlay := portsmocks.NewMockOverlay(t)
				recorder.EXPECT().Start(mock.Anything).Return(rec, nil).Once()
				rec.EXPECT().Done().Return(nil)
				rec.EXPECT().Stop().Return(domain.Audio{Data: []byte("RIFF")}, nil).Once()
				if mode == "speech" {
					stt.EXPECT().Transcribe(mock.Anything, mock.Anything, "").Return("", failure).Once()
				} else {
					stt.EXPECT().Transcribe(mock.Anything, mock.Anything, "").Return("note", nil).Once()
				}
				overlay.EXPECT().Show(mock.Anything).Run(func(v domain.View) {
					if v.Phase == domain.PhaseError {
						require.Equal(t, want, v.Message)
						require.NotContains(t, v.Message, marker)
					}
				})
				overlay.EXPECT().Close().Return(nil).Once()
				start := time.Now()
				cmds := make(chan domain.Press, 1)
				cmds <- domain.Press{Cmd: domain.CommandPress, At: start.Add(time.Second)}
				s := &core.Session{Kind: core.KindCommand, Mode: domain.ModeHeadless, Start: start, Recorder: recorder, Transcriber: stt, Overlay: overlay, Command: agentCommand{sink: agent, provider: "anthropic"}, SpeechProvider: "chatgpt", Log: log, Timeout: time.Second}
				err = runSession(context.Background(), log, &config.Config{}, s, cmds, "command")
				require.Contains(t, logs.String(), "msg=command")
			}
			require.ErrorIs(t, err, failure)
			require.NotContains(t, logs.String(), marker)
			require.Equal(t, want, domain.CommandErrorMessage(err))
		})
	}
}

func TestNewAgentWiresDesktopMode(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	t.Setenv("XDG_RUNTIME_DIR", "/run/user/test")
	t.Setenv("WAYLAND_DISPLAY", "wayland-7")
	cfg, _, err := config.Load()
	require.NoError(t, err)
	cfg.Agent.DesktopSession = "work"
	res := newDesktopResources()
	t.Cleanup(func() { require.NoError(t, res.Close()) })

	a := newAgent(cfg, slog.New(slog.DiscardHandler), res)
	require.IsType(t, headless.Executors{}, a.Modes[domain.ModeHeadless])
	ex, ok := a.Modes[domain.ModeDesktop].(desktop.Executors)
	require.True(t, ok)
	require.Equal(t, "work", ex.Opts.SessionID)
	require.Equal(t, "/run/user/test", ex.Opts.RuntimeDir)
	require.Equal(t, "wayland-7", ex.Opts.Display)
	require.Same(t, res.highlighter, ex.Opts.Highlighter)
	require.Equal(t, 6*time.Second, ex.Opts.Linger)
	require.Same(t, res.capture, ex.Opts.Capture)
	require.Nil(t, a.Confirm)
}

func TestNewAgentSinkWithholdsVision(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	cfg, _, err := config.Load()
	require.NoError(t, err)
	res := newDesktopResources()
	t.Cleanup(func() { require.NoError(t, res.Close()) })
	confirm := portsmocks.NewMockConfirmer(t)

	sink := newAgentSink(cfg, slog.New(slog.DiscardHandler), res, agentOptions{Confirm: confirm, NoVision: true})
	require.Same(t, confirm, sink.Confirm)
	require.IsType(t, textOnlyPlanner{}, sink.Planner)

	sink = newAgentSink(cfg, slog.New(slog.DiscardHandler), res, agentOptions{})
	require.Nil(t, sink.Confirm)
	_, wrapped := sink.Planner.(textOnlyPlanner)
	require.False(t, wrapped)
}
