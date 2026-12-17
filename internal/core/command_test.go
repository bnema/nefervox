package core

import (
	"bytes"
	"context"
	"errors"
	"io"
	"log/slog"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"

	"bnema.dev/nefervox/internal/domain"
	portsmocks "bnema.dev/nefervox/internal/mocks/ports"
)

// cmdFixture is a command session over mocks. events records the order of
// the calls that matter; sink, fallback and live are mocks without
// expectations, so any call to them fails the test.
type cmdFixture struct {
	s       *Session
	rec     *portsmocks.MockRecording
	stt     *portsmocks.MockTranscriber
	modes   *portsmocks.MockModeStore
	command *portsmocks.MockCommandSink
	overlay *portsmocks.MockOverlay
	views   []domain.View
	events  []string
	logs    bytes.Buffer
	done    chan struct{} // the recorder ending on its own
}

var t0 = time.Date(2026, 12, 16, 11, 0, 0, 0, time.UTC)

func newCmdFixture(t *testing.T) *cmdFixture {
	f := &cmdFixture{
		rec:     portsmocks.NewMockRecording(t),
		stt:     portsmocks.NewMockTranscriber(t),
		modes:   portsmocks.NewMockModeStore(t),
		command: portsmocks.NewMockCommandSink(t),
		overlay: portsmocks.NewMockOverlay(t),
		done:    make(chan struct{}),
	}
	recorder := portsmocks.NewMockRecorder(t)
	recorder.EXPECT().Start(mock.Anything).Return(f.rec, nil)
	f.rec.EXPECT().Done().Return(f.done).Maybe()
	f.overlay.EXPECT().Show(mock.Anything).Run(func(v domain.View) { f.views = append(f.views, v) })
	f.overlay.EXPECT().Close().Return(nil)
	f.s = &Session{
		Recorder: recorder, Transcriber: f.stt, Overlay: f.overlay, Timeout: time.Second,
		Sink: portsmocks.NewMockTextSink(t), Fallback: portsmocks.NewMockTextSink(t),
		Kind: KindCommand, Mode: domain.ModeDesktop, Modes: f.modes, Command: f.command,
		Log:   slog.New(slog.NewTextHandler(&f.logs, &slog.HandlerOptions{Level: slog.LevelDebug})),
		Start: t0,
	}
	return f
}

func (f *cmdFixture) expectFinish(mode domain.CommandMode, submitErr error) {
	f.modes.EXPECT().Save(mode).RunAndReturn(func(domain.CommandMode) error {
		f.events = append(f.events, "save")
		return nil
	}).Once()
	f.rec.EXPECT().Stop().RunAndReturn(func() (domain.Audio, error) {
		f.events = append(f.events, "stop")
		return domain.Audio{Data: []byte("RIFF"), Filename: "x.wav", MIMEType: "audio/wav"}, nil
	}).Once()
	f.stt.EXPECT().Transcribe(mock.Anything, mock.Anything, "").Return(" ouvre\nfirefox ", nil).Once()
	f.command.EXPECT().Submit(mock.Anything, mode, "ouvre firefox").RunAndReturn(
		func(context.Context, domain.CommandMode, string) (domain.CommandResult, error) {
			f.events = append(f.events, "submit")
			return domain.CommandResult{}, submitErr
		}).Once()
}

func (f *cmdFixture) modesShown() []domain.CommandMode {
	var m []domain.CommandMode
	for _, v := range f.views {
		if v.Phase == domain.PhaseRecording {
			m = append(m, v.Mode)
		}
	}
	return m
}

// at is a command that arrived ms milliseconds after the first press (t0).
func at(cmd domain.Command, ms int) domain.Press {
	return domain.Press{Cmd: cmd, At: t0.Add(time.Duration(ms) * time.Millisecond)}
}

func presses(cmds ...domain.Press) chan domain.Press {
	c := make(chan domain.Press, len(cmds))
	for _, x := range cmds {
		c <- x
	}
	return c
}

func TestCommandTogglesThenFinishes(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		// first press at 0; toggles at 100 and 450; finish at 900.
		f := newCmdFixture(t)
		f.expectFinish(domain.ModeDesktop, nil)
		cmds := presses(at(domain.CommandPress, 100), at(domain.CommandPress, 450), at(domain.CommandPress, 900))

		require.NoError(t, f.s.Run(context.Background(), cmds))

		assert.Equal(t, []string{"save", "stop", "submit"}, f.events)
		assert.Equal(t, []domain.CommandMode{domain.ModeDesktop, domain.ModeHeadless, domain.ModeDesktop}, f.modesShown())
		for _, v := range f.views[:3] {
			assert.NotNil(t, v.Level)
			assert.False(t, v.Started.IsZero())
		}
		assert.Equal(t, domain.PhaseDone, f.views[len(f.views)-1].Phase)
	})
}

func TestCommandFinishSavesAndSubmitsFinishedMode(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newCmdFixture(t)
		f.expectFinish(domain.ModeHeadless, nil)

		require.NoError(t, f.s.Run(context.Background(), presses(at(domain.CommandPress, 100), at(domain.CommandPress, 700))))
		assert.Equal(t, []string{"save", "stop", "submit"}, f.events)
	})
}

func TestCommandUnavailableMessage(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newCmdFixture(t)
		f.expectFinish(domain.ModeHeadless, domain.ErrCommandUnavailable)

		err := f.s.Run(context.Background(), presses(at(domain.CommandPress, 100), at(domain.CommandPress, 700)))

		require.ErrorIs(t, err, domain.ErrCommandUnavailable)
		assert.Equal(t, []string{"save", "stop", "submit"}, f.events)
		last := f.views[len(f.views)-1]
		assert.Equal(t, domain.PhaseError, last.Phase)
		assert.Equal(t, "Desktop commands are not available yet", last.Message)
	})
}

func TestCommandSubmitsOnlyFinalTranscript(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newCmdFixture(t)
		f.modes.EXPECT().Save(domain.ModeDesktop).Return(nil).Once()
		stopped := false
		f.rec.EXPECT().Stop().RunAndReturn(func() (domain.Audio, error) {
			stopped = true
			return domain.Audio{Data: []byte("RIFF")}, nil
		}).Once()
		f.command.EXPECT().Submit(mock.Anything, domain.ModeDesktop, "ouvre le fichier").RunAndReturn(
			func(context.Context, domain.CommandMode, string) (domain.CommandResult, error) {
				assert.True(t, stopped, "Submit must run after Stop")
				return domain.CommandResult{}, nil
			}).Once()
		// Live typing is configured with a streamer but must stay unused: the
		// LiveSink mock has no Open expectation.
		f.rec.EXPECT().PCM().Return(io.NopCloser(strings.NewReader("pcm")))
		f.s.Streamer = newStreamer(t, func(_ context.Context, r io.Reader, _ string, update func(string)) (string, error) {
			update("ouvre")
			update("ouvre le")
			_, _ = io.Copy(io.Discard, r)
			return "ouvre le fichier", nil
		})
		f.s.Live = portsmocks.NewMockLiveSink(t)
		f.s.TrailingSpace = true

		require.NoError(t, f.s.Run(context.Background(), presses(at(domain.CommandPress, 700))))
		// Sink and Fallback are mocks without expectations: a call would have failed.
	})
}

func TestCommandCancelMidCycle(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newCmdFixture(t)
		f.rec.EXPECT().Cancel().Return().Once()

		err := f.s.Run(context.Background(), presses(at(domain.CommandPress, 100), at(domain.CommandCancel, 150)))

		require.ErrorIs(t, err, domain.ErrCanceled)
		assert.Equal(t, []domain.CommandMode{domain.ModeDesktop, domain.ModeHeadless}, f.modesShown())
		// No Save, Stop or Submit expectation: any call would have failed.
	})
}

func TestCommandIgnoresToggle(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newCmdFixture(t)
		f.expectFinish(domain.ModeDesktop, nil)

		require.NoError(t, f.s.Run(context.Background(), presses(at(domain.CommandToggle, 50), at(domain.CommandPress, 700))))

		assert.Equal(t, []domain.CommandMode{domain.ModeDesktop}, f.modesShown(), "pill unchanged")
		assert.Contains(t, f.logs.String(), "toggle ignored")
	})
}

func TestCommandSaveErrorIsLoggedNotFatal(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newCmdFixture(t)
		f.modes.EXPECT().Save(domain.ModeDesktop).Return(errors.New("disk full")).Once()
		f.rec.EXPECT().Stop().Return(domain.Audio{Data: []byte("RIFF")}, nil).Once()
		f.stt.EXPECT().Transcribe(mock.Anything, mock.Anything, "").Return("salut", nil).Once()
		f.command.EXPECT().Submit(mock.Anything, domain.ModeDesktop, "salut").Return(domain.CommandResult{}, nil).Once()

		require.NoError(t, f.s.Run(context.Background(), presses(at(domain.CommandPress, 700))))
		assert.Contains(t, f.logs.String(), "command mode not saved")
		assert.NotContains(t, f.logs.String(), "disk full")
	})
}

func TestDictationIgnoresCommandPress(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newFixture(t)
		var logs bytes.Buffer
		f.s.Log = slog.New(slog.NewTextHandler(&logs, &slog.HandlerOptions{Level: slog.LevelDebug}))
		stopped := make(chan struct{})
		f.rec.EXPECT().Stop().RunAndReturn(func() (domain.Audio, error) {
			close(stopped)
			return f.audio(), nil
		}).Once()
		f.stt.EXPECT().Transcribe(mock.Anything, mock.Anything, "").Return("ouvre firefox", nil).Once()
		f.sink.EXPECT().Insert(mock.Anything, "ouvre firefox").Return(nil).Once()
		cmds := make(chan domain.Press) // unbuffered: each send is consumed

		errc := make(chan error, 1)
		go func() { errc <- f.s.Run(context.Background(), cmds) }()
		cmds <- domain.Press{Cmd: domain.CommandPress}
		synctest.Wait()
		select {
		case <-stopped:
			t.Fatal("a command press stopped the dictation")
		default:
		}
		assert.Contains(t, logs.String(), "command press ignored during a dictation")

		cmds <- domain.Press{Cmd: domain.CommandToggle}
		require.NoError(t, <-errc)
		assert.Equal(t, []domain.Phase{domain.PhaseRecording, domain.PhaseTranscribing, domain.PhaseDone}, f.phases)
	})
}

// Cancel while the transcription runs: no Submit. The mode was already saved
// by the finish press.
func TestCommandCancelDuringTranscription(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newCmdFixture(t)
		f.modes.EXPECT().Save(domain.ModeDesktop).Return(nil).Once()
		f.rec.EXPECT().Stop().Return(domain.Audio{Data: []byte("RIFF")}, nil).Once()
		f.stt.EXPECT().Transcribe(mock.Anything, mock.Anything, "").RunAndReturn(
			func(ctx context.Context, _ domain.Audio, _ string) (string, error) {
				<-ctx.Done()
				return "", ctx.Err()
			}).Once()
		cmds := make(chan domain.Press)

		errc := make(chan error, 1)
		go func() { errc <- f.s.Run(context.Background(), cmds) }()
		cmds <- at(domain.CommandPress, 700)
		synctest.Wait() // Transcribe is blocked
		cmds <- at(domain.CommandCancel, 800)

		require.ErrorIs(t, <-errc, domain.ErrCanceled)
	})
}

// Cancel while Submit runs: its context ends and the session is canceled.
func TestCommandCancelDuringSubmit(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newCmdFixture(t)
		f.modes.EXPECT().Save(domain.ModeDesktop).Return(nil).Once()
		f.rec.EXPECT().Stop().Return(domain.Audio{Data: []byte("RIFF")}, nil).Once()
		f.stt.EXPECT().Transcribe(mock.Anything, mock.Anything, "").Return("salut", nil).Once()
		f.command.EXPECT().Submit(mock.Anything, domain.ModeDesktop, "salut").RunAndReturn(
			func(ctx context.Context, _ domain.CommandMode, _ string) (domain.CommandResult, error) {
				<-ctx.Done()
				return domain.CommandResult{}, ctx.Err()
			}).Once()
		cmds := make(chan domain.Press)

		errc := make(chan error, 1)
		go func() { errc <- f.s.Run(context.Background(), cmds) }()
		cmds <- at(domain.CommandPress, 700)
		synctest.Wait() // Submit is blocked
		cmds <- at(domain.CommandCancel, 800)

		require.ErrorIs(t, <-errc, domain.ErrCanceled)
	})
}

// A recorder that ends on its own (time limit) stops a command session
// without a finish press: the mode in use is still saved, once. The recorder
// is already finished, so Stop comes first.
func TestCommandTimedStopSavesMode(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newCmdFixture(t)
		f.s.Mode = domain.ModeHeadless
		f.expectFinish(domain.ModeHeadless, nil)
		close(f.done)

		require.NoError(t, f.s.Run(context.Background(), make(chan domain.Press)))

		assert.Equal(t, []string{"stop", "save", "submit"}, f.events)
	})
}

// A press that arrived 500 ms after the first press finishes the command even
// when the session consumes it much later (provider and recorder startup).
func TestCommandLateConsumptionStillFinishes(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newCmdFixture(t)
		f.expectFinish(domain.ModeDesktop, nil)
		time.Sleep(10 * time.Second) // the session starts long after t0

		require.NoError(t, f.s.Run(context.Background(), presses(at(domain.CommandPress, 500))))

		assert.Equal(t, []string{"save", "stop", "submit"}, f.events)
		assert.Equal(t, []domain.CommandMode{domain.ModeDesktop}, f.modesShown())
	})
}

// Presses buffered during startup are classified by their arrival times, not
// by when they are consumed: 100 ms, then 600 ms later, is toggle then finish.
func TestCommandBufferedPressesUseArrivalTime(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newCmdFixture(t)
		f.expectFinish(domain.ModeHeadless, nil)
		time.Sleep(10 * time.Second)

		cmds := presses(at(domain.CommandPress, 100), at(domain.CommandPress, 700))
		require.NoError(t, f.s.Run(context.Background(), cmds))

		assert.Equal(t, []string{"save", "stop", "submit"}, f.events)
		assert.Equal(t, []domain.CommandMode{domain.ModeDesktop, domain.ModeHeadless}, f.modesShown())
	})
}

// Without Start, the cycle starts at Run.
func TestCommandZeroStartUsesRunStart(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newCmdFixture(t)
		f.s.Start = time.Time{}
		f.expectFinish(domain.ModeHeadless, nil)
		now := time.Now()

		cmds := presses(
			domain.Press{Cmd: domain.CommandPress, At: now.Add(100 * time.Millisecond)},
			domain.Press{Cmd: domain.CommandPress, At: now.Add(700 * time.Millisecond)})
		require.NoError(t, f.s.Run(context.Background(), cmds))
		assert.Equal(t, []string{"save", "stop", "submit"}, f.events)
	})
}

func TestCommandShowsWorkingThenSummary(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newCmdFixture(t)
		f.s.Mode = domain.ModeHeadless
		f.modes.EXPECT().Save(domain.ModeHeadless).Return(nil).Once()
		f.rec.EXPECT().Stop().Return(domain.Audio{Data: []byte("RIFF")}, nil).Once()
		f.stt.EXPECT().Transcribe(mock.Anything, mock.Anything, "").Return("salut", nil).Once()
		f.command.EXPECT().Submit(mock.Anything, domain.ModeHeadless, "salut").RunAndReturn(
			func(context.Context, domain.CommandMode, string) (domain.CommandResult, error) {
				assert.Equal(t, domain.PhaseWorking, f.views[len(f.views)-1].Phase)
				return domain.CommandResult{Summary: "done"}, nil
			}).Once()

		require.NoError(t, f.s.Run(context.Background(), presses(at(domain.CommandPress, 700))))
		var phases []domain.Phase
		for _, v := range f.views {
			phases = append(phases, v.Phase)
		}
		assert.Equal(t, []domain.Phase{domain.PhaseRecording, domain.PhaseTranscribing, domain.PhaseWorking, domain.PhaseDone}, phases)
		assert.Equal(t, "done", f.views[len(f.views)-1].Message)
	})
}

func TestCommandSummaryLinger(t *testing.T) {
	for _, tc := range []struct {
		dismiss string
		mode    domain.CommandMode
		want    time.Duration
	}{
		// DesktopLinger is set in every case: only desktop commands use it.
		{"timer", domain.ModeHeadless, 3 * time.Second},
		{"timer", domain.ModeDesktop, 6 * time.Second},
		{"press", domain.ModeHeadless, 0},
		{"press", domain.ModeDesktop, 0},
		{"cancel", domain.ModeHeadless, 0},
		{"cancel", domain.ModeDesktop, 0},
	} {
		t.Run(tc.dismiss+"/"+tc.mode.String(), func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				f := newCmdFixture(t)
				f.s.Mode, f.s.DesktopLinger = tc.mode, 6*time.Second
				f.modes.EXPECT().Save(tc.mode).Return(nil).Once()
				f.rec.EXPECT().Stop().Return(domain.Audio{Data: []byte("RIFF")}, nil).Once()
				f.stt.EXPECT().Transcribe(mock.Anything, mock.Anything, "").Return("note", nil).Once()
				f.command.EXPECT().Submit(mock.Anything, tc.mode, "note").Return(domain.CommandResult{Summary: "done"}, nil).Once()
				ctx, cancel := context.WithCancel(context.Background())
				defer cancel()
				cmds := presses(at(domain.CommandPress, 700))
				done := make(chan error, 1)
				start := time.Now()
				go func() { done <- f.s.Run(ctx, cmds) }()
				synctest.Wait()
				require.NotEmpty(t, f.views)
				require.Equal(t, domain.PhaseDone, f.views[len(f.views)-1].Phase)
				f.overlay.AssertNotCalled(t, "Close")
				switch tc.dismiss {
				case "press":
					cmds <- at(domain.CommandPress, 800)
				case "cancel":
					cancel()
				}
				require.NoError(t, <-done)
				require.Equal(t, tc.want, time.Since(start))
			})
		})
	}
}

func TestDictationDoesNotUseSuccessLinger(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newFixture(t)
		f.s.SuccessLinger = 3 * time.Second
		f.rec.EXPECT().Stop().Return(f.audio(), nil).Once()
		f.stt.EXPECT().Transcribe(mock.Anything, mock.Anything, "").Return("note", nil).Once()
		f.sink.EXPECT().Insert(mock.Anything, "note").Return(nil).Once()
		start := time.Now()
		require.NoError(t, f.s.Run(context.Background(), toggled()))
		require.Zero(t, time.Since(start))
	})
}
