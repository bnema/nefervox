package main

import (
	"bytes"
	"context"
	"fmt"
	"log/slog"
	"testing"
	"time"

	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"

	"bnema.dev/nefervox/internal/adapters/config"
	"bnema.dev/nefervox/internal/core"
	"bnema.dev/nefervox/internal/domain"
	portsmocks "bnema.dev/nefervox/internal/mocks/ports"
	"bnema.dev/nefervox/internal/ports"
)

func TestAgentUsage(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	require.ErrorContains(t, run(slog.New(slog.DiscardHandler), []string{"agent"}), "usage: nefervox agent TEXT")
}

func TestCommandFailureLogPrivacy(t *testing.T) {
	const marker = "SECRET-MARKER-42"
	failure := fmt.Errorf("%w: %s", domain.ErrUnauthorized, marker)
	for _, mode := range []string{"agent", "voice"} {
		t.Run(mode, func(t *testing.T) {
			t.Setenv("XDG_CONFIG_HOME", t.TempDir())
			var logs bytes.Buffer
			log := slog.New(slog.NewTextHandler(&logs, nil))
			planner := portsmocks.NewMockPlanner(t)
			planner.EXPECT().Check().Return(false, failure).Once()
			agent := &core.Agent{Planner: planner, Log: log}
			var err error
			if mode == "agent" {
				err = runWithAgent(log, []string{"agent", "note"}, func(*config.Config, *slog.Logger) ports.CommandSink { return agent })
				require.Contains(t, logs.String(), "msg=nefervox")
			} else {
				rec := portsmocks.NewMockRecording(t)
				recorder := portsmocks.NewMockRecorder(t)
				stt := portsmocks.NewMockTranscriber(t)
				overlay := portsmocks.NewMockOverlay(t)
				recorder.EXPECT().Start(mock.Anything).Return(rec, nil).Once()
				rec.EXPECT().Done().Return(nil)
				rec.EXPECT().Stop().Return(domain.Audio{Data: []byte("RIFF")}, nil).Once()
				stt.EXPECT().Transcribe(mock.Anything, mock.Anything, "").Return("note", nil).Once()
				overlay.EXPECT().Show(mock.Anything).Run(func(v domain.View) {
					if v.Phase == domain.PhaseError {
						require.Contains(t, v.Message, "run nefervox login")
						require.NotContains(t, v.Message, marker)
					}
				})
				overlay.EXPECT().Close().Return(nil).Once()
				start := time.Now()
				cmds := make(chan domain.Press, 1)
				cmds <- domain.Press{Cmd: domain.CommandPress, At: start.Add(time.Second)}
				s := &core.Session{Kind: core.KindCommand, Mode: domain.ModeHeadless, Start: start, Recorder: recorder, Transcriber: stt, Overlay: overlay, Command: agent, Log: log, Timeout: time.Second}
				err = runSession(context.Background(), log, &config.Config{}, s, cmds, "command")
				require.Contains(t, logs.String(), "msg=command")
			}
			require.ErrorIs(t, err, failure)
			require.NotContains(t, logs.String(), marker)
			require.Contains(t, domain.CommandErrorMessage(err), "run nefervox login")
		})
	}
}
