package core

import (
	"context"
	"errors"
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

type fixture struct {
	s       *Session
	rec     *portsmocks.MockRecording
	stt     *portsmocks.MockTranscriber
	sink    *portsmocks.MockTextSink
	fb      *portsmocks.MockTextSink
	overlay *portsmocks.MockOverlay
	phases  []domain.Phase
	done    chan struct{}
}

func newFixture(t *testing.T) *fixture {
	f := &fixture{
		rec:     portsmocks.NewMockRecording(t),
		stt:     portsmocks.NewMockTranscriber(t),
		sink:    portsmocks.NewMockTextSink(t),
		fb:      portsmocks.NewMockTextSink(t),
		overlay: portsmocks.NewMockOverlay(t),
		done:    make(chan struct{}),
	}
	recorder := portsmocks.NewMockRecorder(t)
	recorder.EXPECT().Start(mock.Anything).Return(f.rec, nil)
	f.rec.EXPECT().Done().Return(f.done).Maybe()
	f.overlay.EXPECT().Show(mock.Anything).Run(func(v domain.View) { f.phases = append(f.phases, v.Phase) })
	f.overlay.EXPECT().Close().Return(nil)
	f.overlay.EXPECT().Drain().Return(closedDrain()).Maybe()
	f.s = &Session{Recorder: recorder, Transcriber: f.stt, Sink: f.sink, Fallback: f.fb, Overlay: f.overlay, Timeout: time.Second}
	return f
}

func (f *fixture) audio() domain.Audio {
	return domain.Audio{Data: []byte("RIFF"), Filename: "x.wav", MIMEType: "audio/wav"}
}

func toggled() chan domain.Press {
	c := make(chan domain.Press, 1)
	c <- domain.Press{Cmd: domain.CommandToggle}
	return c
}

func TestToggleTranscribesAndInserts(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newFixture(t)
		f.rec.EXPECT().Stop().Return(f.audio(), nil)
		f.stt.EXPECT().Transcribe(mock.Anything, mock.Anything, "fr").Return("  bonjour\nle monde\t! ", nil)
		f.sink.EXPECT().Insert(mock.Anything, "bonjour le monde !").Return(nil)
		f.s.Language = "fr"

		require.NoError(t, f.s.Run(context.Background(), toggled()))
		assert.Equal(t, []domain.Phase{domain.PhaseRecording, domain.PhaseTranscribing, domain.PhaseDone}, f.phases)
	})
}

func TestTrailingSpace(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newFixture(t)
		f.rec.EXPECT().Stop().Return(f.audio(), nil)
		f.stt.EXPECT().Transcribe(mock.Anything, mock.Anything, "").Return("bonjour ", nil)
		f.sink.EXPECT().Insert(mock.Anything, "bonjour ").Return(nil)
		f.s.TrailingSpace = true

		require.NoError(t, f.s.Run(context.Background(), toggled()))
	})
}

func TestCancelDiscards(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newFixture(t)
		f.rec.EXPECT().Cancel().Return()
		cmds := make(chan domain.Press, 1)
		cmds <- domain.Press{Cmd: domain.CommandCancel}

		require.ErrorIs(t, f.s.Run(context.Background(), cmds), domain.ErrCanceled)
		assert.Equal(t, []domain.Phase{domain.PhaseRecording}, f.phases)
	})
}

func TestRecorderEndStillTranscribes(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newFixture(t)
		close(f.done)
		f.rec.EXPECT().Stop().Return(f.audio(), nil)
		f.stt.EXPECT().Transcribe(mock.Anything, mock.Anything, "").Return("limite", nil)
		f.sink.EXPECT().Insert(mock.Anything, "limite").Return(nil)

		require.NoError(t, f.s.Run(context.Background(), make(chan domain.Press)))
	})
}

func TestSinkFailureUsesFallback(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newFixture(t)
		f.rec.EXPECT().Stop().Return(f.audio(), nil)
		f.stt.EXPECT().Transcribe(mock.Anything, mock.Anything, "").Return("texte", nil)
		f.sink.EXPECT().Insert(mock.Anything, "texte").RunAndReturn(func(context.Context, string) error {
			time.Sleep(200 * time.Millisecond) // asserted in StopToFinal
			return errors.New("no keyboard")
		})
		f.fb.EXPECT().Insert(mock.Anything, "texte").Return(nil)

		require.ErrorContains(t, f.s.Run(context.Background(), toggled()), "typing failed, text copied to clipboard: no keyboard")
		assert.Equal(t, domain.PhaseError, f.phases[len(f.phases)-1])
		require.Equal(t, Stats{StopToFinal: 200 * time.Millisecond, Source: "block"}, f.s.Stats())
	})
}

func TestEmptyTranscriptIsError(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newFixture(t)
		f.rec.EXPECT().Stop().Return(f.audio(), nil)
		f.stt.EXPECT().Transcribe(mock.Anything, mock.Anything, "").Return(" \n ", nil)

		require.ErrorIs(t, f.s.Run(context.Background(), toggled()), domain.ErrNoSpeech)
	})
}

func TestCancelStopsTyping(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newFixture(t)
		cmds := toggled()
		f.rec.EXPECT().Stop().Return(f.audio(), nil)
		f.stt.EXPECT().Transcribe(mock.Anything, mock.Anything, "").Return("long texte", nil)
		f.sink.EXPECT().Insert(mock.Anything, "long texte").RunAndReturn(func(ctx context.Context, _ string) error {
			cmds <- domain.Press{Cmd: domain.CommandCancel}
			<-ctx.Done()
			return ctx.Err()
		})

		require.ErrorIs(t, f.s.Run(context.Background(), cmds), domain.ErrCanceled)
	})
}

func closedDrain() <-chan struct{} {
	ch := make(chan struct{})
	close(ch)
	return ch
}

func TestErrorDisplayDuration(t *testing.T) {
	for _, tc := range []struct {
		n    int
		want time.Duration
	}{{10, 4 * time.Second}, {200, 8 * time.Second}, {1000, 15 * time.Second}} {
		assert.Equal(t, tc.want, ErrorDisplayDuration(strings.Repeat("é", tc.n)))
	}
}

func TestWaitOverlayDrain(t *testing.T) {
	for _, tc := range []struct {
		name   string
		press  domain.Command
		report bool
		want   time.Duration
	}{
		{"drained", 0, false, 9 * time.Second},
		{"cap", 0, false, 60 * time.Second},
		{"report cap", 0, true, 30 * time.Minute},
		{"report next command", domain.CommandPress, true, 61 * time.Second},
		{"next dictation", domain.CommandToggle, false, time.Second},
		{"report cancel", domain.CommandCancel, true, time.Second},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				o := portsmocks.NewMockOverlay(t)
				drained := make(chan struct{})
				cmds := make(chan domain.Press, 1)
				o.EXPECT().Drain().Return(drained).Once()
				start := time.Now()
				if tc.name == "drained" {
					time.AfterFunc(tc.want, func() { close(drained) })
				}
				if tc.want >= time.Minute {
					o.EXPECT().Reporting().Return(tc.report).Once()
				}
				press := domain.Press{Cmd: tc.press, At: start.Add(tc.want)}
				if tc.press != 0 {
					time.AfterFunc(tc.want, func() { cmds <- press })
				}
				if tc.press == domain.CommandCancel {
					o.EXPECT().Close().Return(nil).Once()
				}
				next := WaitOverlayDrain(t.Context(), o, cmds, time.Time{})
				if tc.press == domain.CommandPress || tc.press == domain.CommandToggle {
					assert.Equal(t, &press, next)
				} else {
					assert.Nil(t, next)
				}
				assert.Equal(t, tc.want, time.Since(start))
			})
		})
	}
}

func TestDesktopHighlightAndDrain(t *testing.T) {
	for _, tc := range []struct {
		name                           string
		drain, highlight, cancel, want time.Duration
	}{
		{"highlight outlasts bubbles", time.Second, 5 * time.Second, 0, 5 * time.Second},
		{"bubbles outlast highlight", 5 * time.Second, time.Second, 0, 5 * time.Second},
		{"cancel both", 0, 5 * time.Second, time.Second, time.Second},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				o := portsmocks.NewMockOverlay(t)
				drained := make(chan struct{})
				cmds := make(chan domain.Press, 1)
				o.EXPECT().Drain().Return(drained).Once()
				start := time.Now()
				if tc.drain > 0 {
					time.AfterFunc(tc.drain, func() { close(drained) })
				}
				if tc.cancel > 0 {
					time.AfterFunc(tc.cancel, func() { cmds <- domain.Press{Cmd: domain.CommandCancel} })
				}
				if tc.cancel > 0 {
					o.EXPECT().Close().Return(nil).Once()
				}
				WaitOverlayDrain(t.Context(), o, cmds, start.Add(tc.highlight))
				assert.Equal(t, tc.want, time.Since(start))
			})
		})
	}
}

func TestWaitOverlayDrainKeepsQueuedPress(t *testing.T) {
	for _, tc := range []struct {
		name string
		cap  bool
		cmd  domain.Command
	}{
		{"ready drain and command", false, domain.CommandPress},
		{"ready drain and cancel", false, domain.CommandCancel},
		{"command queued at cap", true, domain.CommandToggle},
		{"cancel queued at cap", true, domain.CommandCancel},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				o := portsmocks.NewMockOverlay(t)
				cmds := make(chan domain.Press, 1)
				press := domain.Press{Cmd: tc.cmd, At: time.Now()}
				if tc.cap {
					o.EXPECT().Drain().Return(make(chan struct{})).Once()
					o.EXPECT().Reporting().Run(func() { cmds <- press }).Return(false).Once()
				} else {
					cmds <- press
					o.EXPECT().Drain().Return(closedDrain()).Once()
				}
				if tc.cmd == domain.CommandCancel {
					o.EXPECT().Close().Return(nil).Once()
				}
				got := WaitOverlayDrain(t.Context(), o, cmds, time.Time{})
				if tc.cmd == domain.CommandCancel {
					assert.Nil(t, got)
				} else {
					assert.Equal(t, &press, got)
				}
			})
		})
	}
}
