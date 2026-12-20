package core

import (
	"context"
	"testing"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"

	"bnema.dev/nefervox/internal/domain"
	portsmocks "bnema.dev/nefervox/internal/mocks/ports"
)

func TestSessionConfirm(t *testing.T) {
	for _, tc := range []struct {
		name             string
		press            domain.Command
		pressAt          time.Duration // After the prompt appears.
		timeout, elapsed time.Duration
		want             bool
		question         bool
	}{
		{"press after grace", domain.CommandPress, 250 * time.Millisecond, time.Second, 0, true, false},
		{"press inside grace", domain.CommandPress, 100 * time.Millisecond, time.Second, time.Second, false, false},
		{"stale press and default timeout", 0, 0, 0, 15 * time.Second, false, false},
		{"configured timeout", 0, 0, 2 * time.Second, 2 * time.Second, false, false},
		{"cancel", domain.CommandCancel, 0, time.Second, 0, false, false},
		{"question timeout", 0, 0, 2 * time.Second, 30 * time.Second, false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				f := newCmdFixture(t)
				f.s.ConfirmTimeout = tc.timeout
				f.modes.EXPECT().Save(domain.ModeDesktop).Return(nil).Once()
				f.rec.EXPECT().Stop().Return(domain.Audio{Data: []byte("RIFF")}, nil).Once()
				f.stt.EXPECT().Transcribe(mock.Anything, mock.Anything, "").Return("close Firefox", nil).Once()
				cmds := make(chan domain.Press)
				entered, prompt := make(chan struct{}), make(chan struct{})
				const message = "Close Firefox? Press the command key to confirm"
				var confirmed bool
				var confirmErr error
				var elapsed time.Duration
				f.command.EXPECT().Submit(mock.Anything, domain.ModeDesktop, "close Firefox").RunAndReturn(func(ctx context.Context, _ domain.CommandMode, _ string) (domain.CommandResult, error) {
					close(entered)
					<-prompt
					start := time.Now()
					confirmed, confirmErr = f.s.Confirm(ctx, domain.ConfirmRequest{Prompt: message, Question: tc.question})
					elapsed = time.Since(start)
					if tc.question && confirmErr == domain.ErrQuestionTimedOut {
						return domain.CommandResult{}, nil
					}
					return domain.CommandResult{}, confirmErr
				}).Once()
				done := make(chan error, 1)
				go func() { done <- f.s.Run(t.Context(), cmds) }()
				cmds <- at(domain.CommandPress, 900)
				<-entered
				// Queue a press during Submit but before the prompt is active.
				stale := domain.Press{Cmd: domain.CommandPress, At: time.Now().Add(-time.Millisecond)}
				cmds <- stale
				synctest.Wait()
				close(prompt)
				synctest.Wait()
				require.Equal(t, domain.View{Phase: domain.PhaseConfirm, Message: message, Question: tc.question}, f.views[len(f.views)-1])
				// A delayed delivery of a pre-prompt press must also be ignored.
				cmds <- stale
				synctest.Wait()
				if tc.press != 0 {
					cmds <- domain.Press{Cmd: tc.press, At: time.Now().Add(tc.pressAt)}
				}
				err := <-done
				require.Equal(t, tc.want, confirmed)
				require.Equal(t, tc.elapsed, elapsed)
				if tc.press == domain.CommandCancel {
					require.ErrorIs(t, confirmErr, context.Canceled)
					require.ErrorIs(t, err, domain.ErrCanceled)
					require.Equal(t, domain.View{Phase: domain.PhaseWorking, Message: "Canceled"}, f.views[len(f.views)-1])
				} else {
					if tc.question {
						require.ErrorIs(t, confirmErr, domain.ErrQuestionTimedOut)
					} else {
						require.NoError(t, confirmErr)
					}
					require.NoError(t, err)
					message := "Timed out"
					if tc.want {
						message = "Confirmed"
					}
					require.Equal(t, domain.View{Phase: domain.PhaseWorking, Message: message}, f.views[len(f.views)-2])
				}
				ok, err := f.s.Confirm(t.Context(), domain.ConfirmRequest{Prompt: "after Submit"})
				require.NoError(t, err)
				require.False(t, ok)
			})
		})
	}
}

func TestDictationDoesNotSubmitOrConfirm(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newFixture(t)
		f.s.Command = portsmocks.NewMockCommandSink(t) // No calls expected.
		ok, err := f.s.Confirm(t.Context(), domain.ConfirmRequest{Prompt: "before Submit"})
		require.NoError(t, err)
		require.False(t, ok)
		f.rec.EXPECT().Stop().Return(f.audio(), nil).Once()
		f.stt.EXPECT().Transcribe(mock.Anything, mock.Anything, "").Return("note", nil).Once()
		f.sink.EXPECT().Insert(mock.Anything, "note").RunAndReturn(func(ctx context.Context, _ string) error {
			ok, err := f.s.Confirm(ctx, domain.ConfirmRequest{Prompt: "during dictation"})
			require.NoError(t, err)
			require.False(t, ok)
			return nil
		}).Once()
		require.NoError(t, f.s.Run(t.Context(), presses(at(domain.CommandPress, 100), at(domain.CommandToggle, 900))))
		require.Equal(t, []domain.Phase{domain.PhaseRecording, domain.PhaseTranscribing, domain.PhaseDone}, f.phases)
	})
}
