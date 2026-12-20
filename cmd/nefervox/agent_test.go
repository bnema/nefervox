package main

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"

	"bnema.dev/zerowrap"
	"github.com/rs/zerolog"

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
	require.ErrorContains(t, run(zerowrap.Logger{}, []string{"agent"}), "usage: nefervox agent [--desktop] TEXT")
}

// At the info level a command failure logs the error type only, never its
// text or the transcript; log-level = debug adds both.
func TestCommandFailureLogPrivacy(t *testing.T) {
	const marker = "SECRET-MARKER-42"
	const transcript = "TRANSCRIPT-MARKER-7"
	failure := fmt.Errorf("%w: %s", domain.ErrUnauthorized, marker)
	for _, tc := range []struct{ mode, level string }{
		{"agent", "info"}, {"voice", "info"}, {"speech", "info"},
		{"agent", "debug"}, {"voice", "debug"}, {"speech", "debug"},
	} {
		mode, debug := tc.mode, tc.level == "debug"
		t.Run(mode+"/"+tc.level, func(t *testing.T) {
			dir := t.TempDir()
			t.Setenv("XDG_CONFIG_HOME", dir)
			path := filepath.Join(dir, "nefervox", "config")
			require.NoError(t, os.MkdirAll(filepath.Dir(path), 0700))
			require.NoError(t, os.WriteFile(path, []byte("provider = chatgpt\nagent.provider = anthropic\nlog-level = "+tc.level+"\n"), 0600))
			var logs bytes.Buffer
			log := loggerTo(&logs)
			agentLog := log
			if debug {
				// runWithAgent raises its logger from the config; the
				// session and agent built here take the raised level.
				agentLog.Logger = log.Level(zerolog.DebugLevel)
			}
			planner := portsmocks.NewMockPlanner(t)
			if mode != "speech" {
				planner.EXPECT().Check().Return(false, failure).Once()
			}
			want := "Provider login required: run nefervox login anthropic"
			if mode == "speech" {
				want = "Provider login required: run nefervox login chatgpt"
			}
			agent := &core.Agent{Planner: planner, Log: agentLog, Modes: map[domain.CommandMode]ports.Executors{domain.ModeHeadless: portsmocks.NewMockExecutors(t)}}
			var err error
			if mode == "agent" {
				err = runWithAgent(log, []string{"agent", transcript}, func(_ *config.Config, l zerowrap.Logger, _ agentOptions) ports.CommandSink {
					// dispatch passes the logger raised by log-level.
					require.Equal(t, debug, l.Debug().Enabled())
					return agent
				})
				require.Contains(t, logs.String(), " ERR nefervox component=cli err=")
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
					stt.EXPECT().Transcribe(mock.Anything, mock.Anything, "").Return(transcript, nil).Once()
				}
				overlay.EXPECT().Show(mock.Anything).Run(func(v domain.View) {
					if v.Phase == domain.PhaseError {
						require.Equal(t, want, v.Message)
						require.NotContains(t, v.Message, marker)
					}
				})
				overlay.EXPECT().Close().Return(nil).Once()
				drained := make(chan struct{})
				close(drained)
				overlay.EXPECT().Drain().Return(drained).Once()
				start := time.Now()
				cmds := make(chan domain.Press, 1)
				cmds <- domain.Press{Cmd: domain.CommandPress, At: start.Add(time.Second)}
				s := &core.Session{Kind: core.KindCommand, Mode: domain.ModeHeadless, Start: start, Recorder: recorder, Transcriber: stt, Overlay: overlay, Command: agentCommand{sink: agent, provider: "anthropic"}, SpeechProvider: "chatgpt", Log: agentLog, Timeout: time.Second}
				err = runSession(context.Background(), agentLog, &config.Config{}, s, cmds, "command")
				require.Contains(t, logs.String(), " INF command ")
			}
			require.ErrorIs(t, err, failure)
			if !debug {
				require.NotContains(t, logs.String(), marker)
				require.NotContains(t, logs.String(), transcript)
				require.NotContains(t, logs.String(), "err_text")
				require.NotContains(t, logs.String(), " DBG ")
			} else {
				require.Contains(t, logs.String(), "err_text=")
				require.Contains(t, logs.String(), marker)
				if mode == "agent" {
					require.Contains(t, logs.String(), `DBG error detail component=cli err=*domain.commandLoginError err_text="unauthorized: `+marker)
				}
				if mode != "speech" {
					require.Contains(t, logs.String(), "DBG agent command start")
					require.Contains(t, logs.String(), "text="+transcript)
				}
			}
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
	cfg.Agent.Hands = "yolo"
	cfg.Agent.LaunchTerminals = true
	res := newDesktopResources()
	t.Cleanup(func() { require.NoError(t, res.Close()) })

	a := newAgent(cfg, zerowrap.Logger{}, res)
	require.IsType(t, headless.Executors{}, a.Modes[domain.ModeHeadless])
	ex, ok := a.Modes[domain.ModeDesktop].(desktop.Executors)
	require.True(t, ok)
	require.Equal(t, "work", ex.Opts.NeferWL.SessionID)
	require.Equal(t, "/run/user/test", ex.Opts.NeferWL.RuntimeDir)
	require.Equal(t, "wayland-7", ex.Opts.Display)
	require.Equal(t, "yolo", ex.Opts.Hands)
	require.True(t, ex.Opts.Apps.AllowTerminals)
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

	sink := newAgentSink(cfg, zerowrap.Logger{}, res, agentOptions{Confirm: confirm, NoVision: true})
	require.Same(t, confirm, sink.Confirm)
	require.IsType(t, textOnlyPlanner{}, sink.Planner)

	sink = newAgentSink(cfg, zerowrap.Logger{}, res, agentOptions{})
	require.Nil(t, sink.Confirm)
	_, wrapped := sink.Planner.(textOnlyPlanner)
	require.False(t, wrapped)
}

// Dictation and other commands follow the same rule: error types at info,
// error text only at debug.
func TestDictationFailureLogPrivacy(t *testing.T) {
	const marker = "SECRET-MARKER-43"
	failure := fmt.Errorf("%w: %s", domain.ErrUnauthorized, marker)
	for _, level := range []string{"info", "debug"} {
		t.Run(level, func(t *testing.T) {
			dir := t.TempDir()
			t.Setenv("XDG_CONFIG_HOME", dir)
			path := filepath.Join(dir, "nefervox", "config")
			require.NoError(t, os.MkdirAll(filepath.Dir(path), 0700))
			require.NoError(t, os.WriteFile(path, []byte("log-level = "+level+"\n"), 0600))
			var logs bytes.Buffer
			log := loggerTo(&logs)
			if level == "debug" {
				log.Logger = log.Level(zerolog.DebugLevel)
			}

			// The dictation stats line.
			rec := portsmocks.NewMockRecording(t)
			recorder := portsmocks.NewMockRecorder(t)
			stt := portsmocks.NewMockTranscriber(t)
			overlay := portsmocks.NewMockOverlay(t)
			recorder.EXPECT().Start(mock.Anything).Return(rec, nil).Once()
			rec.EXPECT().Done().Return(nil)
			rec.EXPECT().Stop().Return(domain.Audio{Data: []byte("RIFF")}, nil).Once()
			stt.EXPECT().Transcribe(mock.Anything, mock.Anything, "").Return("", failure).Once()
			overlay.EXPECT().Show(mock.Anything)
			overlay.EXPECT().Close().Return(nil).Once()
			drained := make(chan struct{})
			close(drained)
			overlay.EXPECT().Drain().Return(drained).Once()
			cmds := make(chan domain.Press, 1)
			cmds <- domain.Press{Cmd: domain.CommandToggle}
			s := &core.Session{Recorder: recorder, Transcriber: stt, Overlay: overlay, Log: log, Timeout: time.Second}
			err := runSession(context.Background(), log, &config.Config{}, s, cmds, "dictation")
			require.ErrorIs(t, err, failure)
			require.Contains(t, logs.String(), " INF dictation component=session err=*")

			// A non-command error line: the missing file's path is error text.
			missing := filepath.Join(dir, marker+".wav")
			err = runWithAgent(loggerTo(&logs), []string{"transcribe", missing}, nil)
			require.ErrorIs(t, err, os.ErrNotExist)
			require.Contains(t, logs.String(), " ERR nefervox component=cli err=*fs.PathError")

			if level == "info" {
				require.NotContains(t, logs.String(), marker)
				require.NotContains(t, logs.String(), "err_text")
			} else {
				require.Contains(t, logs.String(), `err_text="transcribe: unauthorized: `+marker)
				for _, line := range strings.Split(logs.String(), "\n") {
					if strings.Contains(line, "err_text=") {
						require.Contains(t, line, " DBG ")
					}
				}
				require.Contains(t, logs.String(), "err_text=\"open "+missing)
			}
		})
	}
}

func TestVoiceSessionLoop(t *testing.T) {
	for _, tc := range []struct {
		name  string
		press domain.Command
		kind  core.Kind
	}{
		{"command", domain.CommandPress, core.KindCommand},
		{"dictation", domain.CommandToggle, core.KindDictation},
		{"cancel", domain.CommandCancel, core.KindCommand},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				start := time.Now()
				next := domain.Press{Cmd: tc.press, At: start.Add(2 * time.Second)}
				cmds := make(chan domain.Press, 1)
				var sessions int
				build := func(kind core.Kind, at time.Time) *core.Session {
					sessions++
					first := sessions == 1
					if first {
						require.Equal(t, core.KindCommand, kind)
						require.Equal(t, start, at)
					} else {
						require.Equal(t, 2, sessions)
						require.Equal(t, tc.kind, kind)
						require.Equal(t, next.At, at)
					}
					o := portsmocks.NewMockOverlay(t)
					o.EXPECT().Show(mock.Anything)
					o.EXPECT().Close().Return(nil).Once()
					drained := make(chan struct{})
					if first {
						o.EXPECT().Drain().Run(func() { cmds <- next }).Return(drained).Once()
					} else {
						close(drained)
						o.EXPECT().Drain().Return(drained).Once()
					}
					rec := portsmocks.NewMockRecording(t)
					recorder := portsmocks.NewMockRecorder(t)
					recorder.EXPECT().Start(mock.Anything).Return(rec, nil).Once()
					rec.EXPECT().Done().Return(nil)
					rec.EXPECT().Stop().Return(domain.Audio{Data: []byte("RIFF")}, nil).Once()
					stt := portsmocks.NewMockTranscriber(t)
					stt.EXPECT().Transcribe(mock.Anything, mock.Anything, "").Return("note", nil).Once()
					s := &core.Session{Kind: kind, Start: at, Recorder: recorder, Transcriber: stt, Overlay: o}
					stop := domain.CommandToggle
					if kind == core.KindCommand {
						stop = domain.CommandPress
						sink := portsmocks.NewMockCommandSink(t)
						sink.EXPECT().Submit(mock.Anything, domain.ModeDesktop, "note").Return(domain.CommandResult{Summary: "Done", Report: true}, nil).Once()
						s.Command = sink
					} else {
						sink := portsmocks.NewMockTextSink(t)
						sink.EXPECT().Insert(mock.Anything, "note").Return(nil).Once()
						s.Sink = sink
					}
					cmds <- domain.Press{Cmd: stop, At: at.Add(time.Second)}
					return s
				}
				require.NoError(t, runSessionLoop(t.Context(), core.KindCommand, start, func(kind core.Kind, at time.Time) (*domain.Press, error) {
					s := build(kind, at)
					err := runSession(t.Context(), zerowrap.Logger{}, &config.Config{}, s, cmds, "test")
					if sessions == 1 && tc.press != domain.CommandCancel {
						require.Equal(t, &next, s.NextPress())
					} else {
						require.Nil(t, s.NextPress())
					}
					return s.NextPress(), err
				}))
				if tc.press == domain.CommandCancel {
					require.Equal(t, 1, sessions)
				} else {
					require.Equal(t, 2, sessions)
				}
			})
		})
	}
}

func TestVoiceInitFailureRetriesQueuedPress(t *testing.T) {
	for _, tc := range []struct {
		press domain.Command
		kind  core.Kind
	}{
		{domain.CommandPress, core.KindCommand},
		{domain.CommandToggle, core.KindDictation},
	} {
		start := time.Now()
		next := domain.Press{Cmd: tc.press, At: start.Add(time.Second)}
		cmds := make(chan domain.Press, 1)
		failure := domain.ErrUnauthorized
		drained := make(chan struct{})
		close(drained)
		attempts := 0
		err := runSessionLoop(t.Context(), core.KindCommand, start, func(kind core.Kind, at time.Time) (*domain.Press, error) {
			attempts++
			o := portsmocks.NewMockOverlay(t)
			o.EXPECT().Show(mock.MatchedBy(func(v domain.View) bool { return v.Phase == domain.PhaseError })).Once()
			o.EXPECT().Close().Return(nil).Once()
			drain := o.EXPECT().Drain().Return(drained).Once()
			if attempts == 1 {
				drain.Run(func(mock.Arguments) { cmds <- next })
			} else {
				require.Equal(t, 2, attempts)
				require.Equal(t, tc.kind, kind)
				require.Equal(t, next.At, at)
			}
			return runVoiceAttempt(t.Context(), zerowrap.Logger{}, &config.Config{}, cmds, kind, o,
				func() (ports.Transcriber, error) { return nil, failure },
				func(ports.Transcriber) *core.Session { t.Fatal("opened session after init failure"); return nil })
		})
		require.ErrorIs(t, err, failure)
		require.Equal(t, 2, attempts)
	}
}

func TestNewAgentSessionStore(t *testing.T) {
	for _, tc := range []struct {
		name         string
		xdg, blocked bool
	}{
		{"xdg state", true, false},
		{"home fallback", false, false},
		{"constructor failure", true, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("XDG_CONFIG_HOME", t.TempDir())
			home := t.TempDir()
			t.Setenv("HOME", home)
			state := filepath.Join(home, ".local", "state")
			xdg := ""
			if tc.xdg {
				state = t.TempDir()
				xdg = state
			}
			t.Setenv("XDG_STATE_HOME", xdg)
			dir := filepath.Join(state, "nefervox", "sessions")
			if tc.blocked {
				require.NoError(t, os.MkdirAll(filepath.Dir(dir), 0700))
				require.NoError(t, os.WriteFile(dir, nil, 0600))
			}
			cfg, _, err := config.Load()
			require.NoError(t, err)
			cfg.Agent.SessionGap, cfg.Agent.SessionRetention = 2*time.Minute, 48*time.Hour
			res := newDesktopResources()
			t.Cleanup(func() { require.NoError(t, res.Close()) })
			var logs bytes.Buffer
			a := newAgent(cfg, zerowrap.New(zerowrap.Config{Format: "json", Output: &logs}), res)
			require.Equal(t, cfg.Agent.SessionGap, a.SessionGap)
			require.Equal(t, cfg.Agent.SessionRetention, a.SessionRetention)
			if tc.blocked {
				require.Nil(t, a.Sessions)
				require.Contains(t, logs.String(), `"level":"warn"`)
				require.Contains(t, logs.String(), `"component":"sessions"`)
				require.Contains(t, logs.String(), `"err_class":"*errors.errorString"`)
				require.NotContains(t, logs.String(), dir)
			} else {
				require.NotNil(t, a.Sessions)
				require.DirExists(t, dir)
				require.Empty(t, logs.String())
			}
		})
	}
}
