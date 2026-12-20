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

func TestErrorDisplayDuration(t *testing.T) {
	for _, tc := range []struct {
		name  string
		runes int
		want  time.Duration
	}{
		{"minimum", 10, 4 * time.Second},
		{"scales with runes", 192, 8 * time.Second}, // Includes the "record: " prefix.,
		{"maximum", 1000, 15 * time.Second},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				f := newFixture(t)
				captureErr := errors.New(strings.Repeat("é", tc.runes))
				f.rec.EXPECT().Stop().Return(domain.Audio{}, captureErr)
				start := time.Now()
				require.ErrorIs(t, f.s.Run(context.Background(), toggled()), captureErr)
				assert.Equal(t, domain.PhaseError, f.phases[len(f.phases)-1])
				assert.Equal(t, tc.want, time.Since(start))
			})
		})
	}
}

func TestCommandEndsErrorLinger(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newFixture(t)
		cmds := toggled()
		f.rec.EXPECT().Stop().Return(f.audio(), nil)
		f.stt.EXPECT().Transcribe(mock.Anything, mock.Anything, "").Return("", nil)
		f.s.ErrorLinger = time.Hour
		start := time.Now()
		go func() {
			synctest.Wait() // Run is lingering on the error
			cmds <- domain.Press{Cmd: domain.CommandToggle}
		}()

		require.ErrorIs(t, f.s.Run(context.Background(), cmds), domain.ErrNoSpeech)
		assert.Less(t, time.Since(start), time.Hour)
	})
}
