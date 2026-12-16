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
	times   []time.Duration // press clock, as offsets from t0; the first is the start
}

var t0 = time.Date(2026, 12, 16, 11, 0, 0, 0, time.UTC)

func newCmdFixture(t *testing.T, times ...int) *cmdFixture {
	f := &cmdFixture{
		rec:     portsmocks.NewMockRecording(t),
		stt:     portsmocks.NewMockTranscriber(t),
		modes:   portsmocks.NewMockModeStore(t),
		command: portsmocks.NewMockCommandSink(t),
		overlay: portsmocks.NewMockOverlay(t),
	}
	for _, ms := range times {
		f.times = append(f.times, time.Duration(ms)*time.Millisecond)
	}
	recorder := portsmocks.NewMockRecorder(t)
	recorder.EXPECT().Start(mock.Anything).Return(f.rec, nil)
	f.rec.EXPECT().Done().Return(make(chan struct{})).Maybe()
	f.overlay.EXPECT().Show(mock.Anything).Run(func(v domain.View) { f.views = append(f.views, v) })
	f.overlay.EXPECT().Close().Return(nil)
	f.s = &Session{
		Recorder: recorder, Transcriber: f.stt, Overlay: f.overlay, Timeout: time.Second,
		Sink: portsmocks.NewMockTextSink(t), Fallback: portsmocks.NewMockTextSink(t),
		Kind: KindCommand, Mode: domain.ModeDesktop, Modes: f.modes, Command: f.command,
		Log: slog.New(slog.NewTextHandler(&f.logs, &slog.HandlerOptions{Level: slog.LevelDebug})),
		now: func() time.Time {
			d := f.times[0]
			f.times = f.times[1:]
			return t0.Add(d)
		},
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
		func(context.Context, domain.CommandMode, string) error {
			f.events = append(f.events, "submit")
			return submitErr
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

func presses(cmds ...domain.Command) chan domain.Command {
	c := make(chan domain.Command, len(cmds))
	for _, x := range cmds {
		c <- x
	}
	return c
}

func TestCommandTogglesThenFinishes(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		// start 0; toggle at 100 and 450; finish at 900.
		f := newCmdFixture(t, 0, 100, 450, 900)
		f.expectFinish(domain.ModeDesktop, nil)
		cmds := presses(domain.CommandPress, domain.CommandPress, domain.CommandPress)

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
		f := newCmdFixture(t, 0, 100, 700)
		f.expectFinish(domain.ModeHeadless, nil)

		require.NoError(t, f.s.Run(context.Background(), presses(domain.CommandPress, domain.CommandPress)))
		assert.Equal(t, []string{"save", "stop", "submit"}, f.events)
	})
}

func TestCommandSubmitFailureKeepsSavedMode(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newCmdFixture(t, 0, 100, 700)
		f.expectFinish(domain.ModeHeadless, domain.ErrCommandUnavailable)

		err := f.s.Run(context.Background(), presses(domain.CommandPress, domain.CommandPress))

		require.ErrorIs(t, err, domain.ErrCommandUnavailable)
		assert.Equal(t, []string{"save", "stop", "submit"}, f.events)
		last := f.views[len(f.views)-1]
		assert.Equal(t, domain.PhaseError, last.Phase)
		assert.Equal(t, domain.ErrCommandUnavailable.Error(), last.Message)
	})
}

func TestCommandNeverTypesOrCopies(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newCmdFixture(t, 0, 700)
		f.modes.EXPECT().Save(domain.ModeDesktop).Return(nil).Once()
		f.rec.EXPECT().Stop().Return(domain.Audio{Data: []byte("RIFF")}, nil).Once()
		f.command.EXPECT().Submit(mock.Anything, domain.ModeDesktop, "ouvre firefox").Return(nil).Once()
		// Live typing is configured with a streamer but must stay unused: the
		// LiveSink mock has no Open expectation.
		f.rec.EXPECT().PCM().Return(io.NopCloser(strings.NewReader("pcm")))
		f.s.Streamer = newStreamer(t, func(_ context.Context, r io.Reader, _ string, _ func(string)) (string, error) {
			_, _ = io.Copy(io.Discard, r)
			return "ouvre firefox", nil
		})
		f.s.Live = portsmocks.NewMockLiveSink(t)
		f.s.TrailingSpace = true

		require.NoError(t, f.s.Run(context.Background(), presses(domain.CommandPress)))
		// Sink and Fallback are mocks without expectations: a call would have failed.
	})
}

func TestCommandCancelMidCycle(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newCmdFixture(t, 0, 100)
		f.rec.EXPECT().Cancel().Return().Once()

		err := f.s.Run(context.Background(), presses(domain.CommandPress, domain.CommandCancel))

		require.ErrorIs(t, err, domain.ErrCanceled)
		assert.Equal(t, []domain.CommandMode{domain.ModeDesktop, domain.ModeHeadless}, f.modesShown())
		// No Save, Stop or Submit expectation: any call would have failed.
	})
}

func TestCommandIgnoresToggle(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newCmdFixture(t, 0, 700)
		f.expectFinish(domain.ModeDesktop, nil)

		require.NoError(t, f.s.Run(context.Background(), presses(domain.CommandToggle, domain.CommandPress)))

		assert.Equal(t, []domain.CommandMode{domain.ModeDesktop}, f.modesShown(), "pill unchanged")
		assert.Contains(t, f.logs.String(), "toggle ignored")
	})
}

func TestCommandSaveErrorIsLoggedNotFatal(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newCmdFixture(t, 0, 700)
		f.modes.EXPECT().Save(domain.ModeDesktop).Return(errors.New("disk full")).Once()
		f.rec.EXPECT().Stop().Return(domain.Audio{Data: []byte("RIFF")}, nil).Once()
		f.stt.EXPECT().Transcribe(mock.Anything, mock.Anything, "").Return("salut", nil).Once()
		f.command.EXPECT().Submit(mock.Anything, domain.ModeDesktop, "salut").Return(nil).Once()

		require.NoError(t, f.s.Run(context.Background(), presses(domain.CommandPress)))
		assert.Contains(t, f.logs.String(), "disk full")
	})
}

func TestDictationIgnoresCommandPress(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newFixture(t)
		f.rec.EXPECT().Stop().Return(f.audio(), nil).Once()
		f.stt.EXPECT().Transcribe(mock.Anything, mock.Anything, "").Return("ouvre firefox", nil).Once()
		f.sink.EXPECT().Insert(mock.Anything, "ouvre firefox").Return(nil).Once()
		cmds := make(chan domain.Command, 2)
		cmds <- domain.CommandPress
		cmds <- domain.CommandToggle

		require.NoError(t, f.s.Run(context.Background(), cmds))
		assert.Equal(t, []domain.Phase{domain.PhaseRecording, domain.PhaseTranscribing, domain.PhaseDone}, f.phases)
	})
}
