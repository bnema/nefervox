package core

import (
	"context"
	"errors"
	"testing"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"

	"bnema.dev/nefervox/internal/domain"
	portsmocks "bnema.dev/nefervox/internal/mocks/ports"
	"bnema.dev/nefervox/internal/ports"
)

func TestAgentRejectsUnsupportedModeOrEmptyText(t *testing.T) {
	for _, tc := range []struct {
		name string
		mode domain.CommandMode
		text string
		want error
	}{
		{"desktop", domain.ModeDesktop, "Write a note", domain.ErrCommandUnavailable},
		{"empty", domain.ModeHeadless, "", domain.ErrNoSpeech},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				a := &Agent{Planner: portsmocks.NewMockPlanner(t), Workspaces: portsmocks.NewMockWorkspaces(t)}
				res, err := a.Submit(context.Background(), tc.mode, tc.text)
				require.ErrorIs(t, err, tc.want)
				require.Empty(t, res)
			})
		})
	}
}

func TestAgentRunsHeadlessCommand(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		planner := portsmocks.NewMockPlanner(t)
		workspaces := portsmocks.NewMockWorkspaces(t)
		conv := portsmocks.NewMockPlanConversation(t)
		ws := portsmocks.NewMockWorkspace(t)
		a := &Agent{Planner: planner, Workspaces: workspaces}

		const transcript = "Write a note"
		const artifact = "/results/note"
		opening, releaseOpen := make(chan struct{}), make(chan struct{})
		firstAct := make(chan struct{})
		var sequence []string // Only the Submit goroutine records these events.
		planner.EXPECT().Check().RunAndReturn(func() (bool, error) {
			sequence = append(sequence, "planner check")
			return false, nil
		}).Once()
		workspaces.EXPECT().Check().RunAndReturn(func() error {
			sequence = append(sequence, "workspace check")
			return nil
		}).Once()
		planner.EXPECT().Begin(transcript, false).RunAndReturn(func(string, bool) ports.PlanConversation {
			sequence = append(sequence, "begin")
			return conv
		}).Once()
		workspaces.EXPECT().Open(mock.Anything, false).RunAndReturn(func(ctx context.Context, _ bool) (ports.Workspace, error) {
			close(opening)
			select {
			case <-releaseOpen:
				return ws, nil
			case <-ctx.Done():
				return nil, ctx.Err()
			}
		}).Once()

		// Release Open only after the first callback has started and is blocked.
		go func() {
			<-firstAct
			synctest.Wait()
			ws.AssertNotCalled(t, "Type", mock.Anything, "Note")
			close(releaseOpen)
		}()

		obs := domain.Observation{EditorFocused: true, Windows: 1}
		ws.EXPECT().Type(mock.Anything, "Note").RunAndReturn(func(context.Context, string) (domain.Observation, error) {
			sequence = append(sequence, "type")
			return obs, nil
		}).Once()
		ws.EXPECT().Key(mock.Anything, "Return").RunAndReturn(func(context.Context, string) (domain.Observation, error) {
			sequence = append(sequence, "key")
			return obs, nil
		}).Once()
		ws.EXPECT().Document(mock.Anything).RunAndReturn(func(context.Context) (string, error) {
			sequence = append(sequence, "document")
			return "Note\n", nil
		}).Once()
		ws.EXPECT().Keep(mock.Anything).RunAndReturn(func(context.Context) (string, error) {
			sequence = append(sequence, "keep")
			return artifact, nil
		}).Once()
		ws.EXPECT().Close().RunAndReturn(func() error {
			sequence = append(sequence, "close")
			return nil
		}).Once()
		var pending []domain.ToolResult
		conv.EXPECT().Turn(mock.Anything, mock.Anything).RunAndReturn(func(_ context.Context, act func(domain.ToolCall) domain.ToolResult) (int, error) {
			sequence = append(sequence, "turn 1")
			<-opening
			close(firstAct)
			for _, call := range []domain.ToolCall{
				{ID: "1", Name: "type_text", Args: []byte(`{"text":"Note"}`)},
				{ID: "2", Name: "press_key", Args: []byte(`{"key":"Return"}`)},
				{ID: "3", Name: "read_document", Args: []byte(`{}`)},
			} {
				pending = append(pending, act(call))
			}
			return 3, nil
		}).Once()
		conv.EXPECT().Turn(mock.Anything, mock.Anything).RunAndReturn(func(_ context.Context, act func(domain.ToolCall) domain.ToolResult) (int, error) {
			sequence = append(sequence, "turn 2")
			require.Equal(t, []domain.ToolResult{
				{CallID: "1", Text: "ok: editor focused, 1 window(s)"},
				{CallID: "2", Text: "ok: editor focused, 1 window(s)"},
				{CallID: "3", Text: "Note\n"},
			}, pending)
			require.Equal(t, domain.ToolResult{CallID: "4", Text: "ok"}, act(domain.ToolCall{
				ID: "4", Name: "finish", Args: []byte(`{"summary":"Note written"}`),
			}))
			return 1, nil
		}).Once()

		res, err := a.Submit(context.Background(), domain.ModeHeadless, transcript)
		require.NoError(t, err)
		require.Equal(t, []string{"planner check", "workspace check", "begin", "turn 1", "type", "key", "document", "turn 2", "keep", "close"}, sequence)
		require.Equal(t, domain.CommandResult{Summary: "Note written", Artifact: artifact}, res)
	})
}

type agentFixture struct {
	a          Agent
	planner    *portsmocks.MockPlanner
	workspaces *portsmocks.MockWorkspaces
	conv       *portsmocks.MockPlanConversation
	ws         *portsmocks.MockWorkspace
}

func newAgentFixture(t *testing.T) *agentFixture {
	f := &agentFixture{planner: portsmocks.NewMockPlanner(t), workspaces: portsmocks.NewMockWorkspaces(t), conv: portsmocks.NewMockPlanConversation(t), ws: portsmocks.NewMockWorkspace(t)}
	f.a = Agent{Planner: f.planner, Workspaces: f.workspaces}
	return f
}

func (f *agentFixture) preflight() {
	f.planner.EXPECT().Check().Return(true, nil).Once()
	f.workspaces.EXPECT().Check().Return(nil).Once()
	f.planner.EXPECT().Begin("request", true).Return(f.conv).Once()
}

func (f *agentFixture) ready() {
	f.preflight()
	f.workspaces.EXPECT().Open(mock.Anything, true).Return(f.ws, nil).Once()
	f.ws.EXPECT().Close().Return(nil).Once()
}

func (f *agentFixture) turn(run func(context.Context, func(domain.ToolCall) domain.ToolResult) (int, error)) {
	f.conv.EXPECT().Turn(mock.Anything, mock.Anything).RunAndReturn(run).Once()
}

func (f *agentFixture) submit(ctx context.Context) (domain.CommandResult, error) {
	return f.a.Submit(ctx, domain.ModeHeadless, "request")
}

func TestAgentPreflightFailures(t *testing.T) {
	for _, plannerFails := range []bool{true, false} {
		name := "workspace"
		if plannerFails {
			name = "planner"
		}
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				f := newAgentFixture(t)
				if plannerFails {
					f.planner.EXPECT().Check().Return(false, domain.ErrCapabilityMissing).Once()
				} else {
					f.planner.EXPECT().Check().Return(true, nil).Once()
					f.workspaces.EXPECT().Check().Return(domain.ErrCapabilityMissing).Once()
				}
				res, err := f.submit(context.Background())
				require.ErrorIs(t, err, domain.ErrCapabilityMissing)
				require.Empty(t, res)
			})
		})
	}
}

func TestAgentFailuresAndBounds(t *testing.T) {
	type actFunc = func(domain.ToolCall) domain.ToolResult
	call := domain.ToolCall{ID: "type", Name: "type_text", Args: []byte(`{"text":"note"}`)}
	look := domain.ToolCall{ID: "look", Name: "look"}
	finish := domain.ToolCall{ID: "finish", Name: "finish", Args: []byte(`{"summary":"done"}`)}
	focused := domain.Observation{EditorFocused: true, Windows: 1}
	for _, tc := range []struct {
		name  string
		want  error
		setup func(*testing.T, *agentFixture, context.CancelFunc)
	}{
		{"open fails", domain.ErrCapabilityMissing, func(t *testing.T, f *agentFixture, _ context.CancelFunc) {
			f.preflight()
			f.workspaces.EXPECT().Open(mock.Anything, true).Return(nil, domain.ErrCapabilityMissing).Once()
			f.turn(func(ctx context.Context, act actFunc) (int, error) {
				require.Equal(t, domain.ToolResult{CallID: "type", IsError: true, Text: domain.ErrCapabilityMissing.Error()}, act(call))
				require.ErrorIs(t, ctx.Err(), context.Canceled)
				return 1, nil
			})
		}},
		{"session lost", domain.ErrSessionLost, func(t *testing.T, f *agentFixture, _ context.CancelFunc) {
			f.ready()
			n := 0
			f.ws.EXPECT().Type(mock.Anything, "note").RunAndReturn(func(context.Context, string) (domain.Observation, error) {
				n++
				if n == 1 {
					return focused, nil
				}
				return domain.Observation{}, domain.ErrSessionLost
			}).Twice()
			f.turn(func(ctx context.Context, act actFunc) (int, error) {
				require.False(t, act(call).IsError)
				require.True(t, act(call).IsError)
				require.ErrorIs(t, ctx.Err(), context.Canceled)
				require.Equal(t, "not executed", act(call).Text)
				return 3, nil
			})
		}},
		{"caller cancels", domain.ErrCanceled, func(t *testing.T, f *agentFixture, cancel context.CancelFunc) {
			f.ready()
			f.ws.EXPECT().Type(mock.Anything, "note").RunAndReturn(func(ctx context.Context, _ string) (domain.Observation, error) {
				cancel()
				return domain.Observation{}, ctx.Err()
			}).Once()
			f.turn(func(_ context.Context, act actFunc) (int, error) {
				require.True(t, act(call).IsError)
				require.Equal(t, "not executed", act(call).Text)
				return 2, nil
			})
		}},
		{"deadline", domain.ErrAgentLimit, func(t *testing.T, f *agentFixture, _ context.CancelFunc) {
			f.ready()
			f.a.Limits.Timeout = 5 * time.Second
			f.turn(func(ctx context.Context, _ actFunc) (int, error) {
				start := time.Now()
				<-ctx.Done()
				require.Equal(t, 5*time.Second, time.Since(start))
				return 0, ctx.Err()
			})
		}},
		{"three errors", domain.ErrAgentLimit, func(t *testing.T, f *agentFixture, _ context.CancelFunc) {
			f.ready()
			f.ws.EXPECT().Type(mock.Anything, "note").Return(domain.Observation{}, domain.ErrActionFailed).Times(3)
			f.turn(func(ctx context.Context, act actFunc) (int, error) {
				for range 3 {
					require.Equal(t, domain.ErrActionFailed.Error(), act(call).Text)
				}
				require.ErrorIs(t, ctx.Err(), context.Canceled)
				return 3, nil
			})
		}},
		{"success resets errors", nil, func(t *testing.T, f *agentFixture, _ context.CancelFunc) {
			f.ready()
			n := 0
			f.ws.EXPECT().Type(mock.Anything, "note").RunAndReturn(func(context.Context, string) (domain.Observation, error) {
				n++
				if n == 3 {
					return focused, nil
				}
				return domain.Observation{}, domain.ErrActionFailed
			}).Times(5)
			f.ws.EXPECT().Keep(mock.Anything).Return("artifact", nil).Once()
			f.turn(func(_ context.Context, act actFunc) (int, error) {
				for i := range 5 {
					require.Equal(t, i != 2, act(call).IsError)
				}
				require.False(t, act(finish).IsError)
				return 6, nil
			})
		}},
		{"uncertain is not replayed", nil, func(t *testing.T, f *agentFixture, _ context.CancelFunc) {
			f.ready()
			f.ws.EXPECT().Type(mock.Anything, "note").Return(domain.Observation{}, domain.ErrActionUncertain).Once()
			f.ws.EXPECT().Keep(mock.Anything).Return("artifact", nil).Once()
			n := 0
			f.conv.EXPECT().Turn(mock.Anything, mock.Anything).RunAndReturn(func(_ context.Context, act actFunc) (int, error) {
				n++
				if n == 1 {
					res := act(call)
					require.True(t, res.IsError)
					require.Contains(t, res.Text, "may have run")
				} else {
					require.False(t, act(finish).IsError)
				}
				return 1, nil
			}).Twice()
		}},
		{"action limit", domain.ErrAgentLimit, func(t *testing.T, f *agentFixture, _ context.CancelFunc) {
			f.ready()
			f.a.Limits.MaxActions = 1
			f.ws.EXPECT().Type(mock.Anything, "note").Return(focused, nil).Once()
			f.turn(func(_ context.Context, act actFunc) (int, error) {
				require.False(t, act(call).IsError)
				require.True(t, act(call).IsError)
				return 2, nil
			})
		}},
		{"shot limit", domain.ErrAgentLimit, func(t *testing.T, f *agentFixture, _ context.CancelFunc) {
			f.ready()
			f.a.Limits.MaxShots = 1
			f.ws.EXPECT().Look(mock.Anything).Return([]byte("PNG"), nil).Once()
			f.turn(func(_ context.Context, act actFunc) (int, error) {
				require.Equal(t, domain.ToolResult{CallID: "look", Text: "screenshot attached", Image: []byte("PNG")}, act(look))
				require.True(t, act(look).IsError)
				return 2, nil
			})
		}},
		{"turn limit", domain.ErrAgentLimit, func(t *testing.T, f *agentFixture, _ context.CancelFunc) {
			f.ready()
			f.a.Limits.MaxTurns = 1
			f.ws.EXPECT().Type(mock.Anything, "note").Return(focused, nil).Once()
			f.turn(func(_ context.Context, act actFunc) (int, error) { require.False(t, act(call).IsError); return 1, nil })
		}},
		{"transient retried once", domain.ErrModelTransient, func(t *testing.T, f *agentFixture, _ context.CancelFunc) {
			f.ready()
			f.a.Limits.MaxTurns = 1
			start := time.Now()
			n := 0
			f.conv.EXPECT().Turn(mock.Anything, mock.Anything).RunAndReturn(func(context.Context, actFunc) (int, error) {
				require.Equal(t, time.Duration(n)*domain.DefaultAgentLimits.RetryDelay, time.Since(start))
				n++
				return 0, domain.ErrModelTransient
			}).Twice()
		}},
		{"transient after action", domain.ErrModelTransient, func(t *testing.T, f *agentFixture, _ context.CancelFunc) {
			f.ready()
			f.ws.EXPECT().Type(mock.Anything, "note").Return(focused, nil).Once()
			f.turn(func(_ context.Context, act actFunc) (int, error) {
				require.False(t, act(call).IsError)
				return 1, domain.ErrModelTransient
			})
		}},
		{"no calls", domain.ErrAgentStopped, func(_ *testing.T, f *agentFixture, _ context.CancelFunc) {
			f.ready()
			f.conv.EXPECT().Turn(mock.Anything, mock.Anything).Return(0, nil).Once()
		}},
		{"focus lost", domain.ErrUnexpectedState, func(t *testing.T, f *agentFixture, _ context.CancelFunc) {
			f.ready()
			f.ws.EXPECT().Type(mock.Anything, "note").Return(domain.Observation{Windows: 1}, nil).Once()
			f.turn(func(_ context.Context, act actFunc) (int, error) {
				require.True(t, act(call).IsError)
				require.Equal(t, "not executed", act(call).Text)
				return 2, nil
			})
		}},
		{"invalid and post-finish calls", nil, func(t *testing.T, f *agentFixture, _ context.CancelFunc) {
			f.ready()
			f.ws.EXPECT().Keep(mock.Anything).Return("artifact", nil).Once()
			f.turn(func(_ context.Context, act actFunc) (int, error) {
				bad := domain.ToolCall{ID: "bad", Name: "type_text", Args: []byte(`{"text":"note","extra":true}`)}
				require.Equal(t, domain.ToolResult{CallID: "bad", Text: domain.ErrBadToolCall.Error(), IsError: true}, act(bad))
				require.False(t, act(finish).IsError)
				require.Equal(t, domain.ToolResult{CallID: "type", Text: "not executed", IsError: true}, act(call))
				return 3, nil
			})
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				ctx, cancel := context.WithCancel(context.Background())
				defer cancel()
				f := newAgentFixture(t)
				tc.setup(t, f, cancel)
				res, err := f.submit(ctx)
				if tc.want == nil {
					require.NoError(t, err)
					require.Equal(t, domain.CommandResult{Summary: "done", Artifact: "artifact"}, res)
				} else {
					require.ErrorIs(t, err, tc.want)
					require.Empty(t, res)
					if tc.name == "deadline" {
						require.ErrorIs(t, err, context.DeadlineExceeded)
					}
				}
			})
		})
	}
}

func TestAgentClosesWorkspaceThatArrivesAfterAbort(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newAgentFixture(t)
		f.preflight()
		// Simulate Open handing back a workspace concurrently with cancellation.
		f.workspaces.EXPECT().Open(mock.Anything, true).RunAndReturn(func(ctx context.Context, _ bool) (ports.Workspace, error) {
			<-ctx.Done()
			return f.ws, nil
		}).Once()
		f.ws.EXPECT().Close().Return(nil).Once()
		f.conv.EXPECT().Turn(mock.Anything, mock.Anything).Return(0, nil).Once()

		res, err := f.submit(context.Background())
		require.ErrorIs(t, err, domain.ErrAgentStopped)
		require.Empty(t, res)
	})
}

func TestAgentReportsCloseErrors(t *testing.T) {
	for _, success := range []bool{true, false} {
		name := "execution failed"
		if success {
			name = "execution succeeded"
		}
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				f := newAgentFixture(t)
				f.preflight()
				f.workspaces.EXPECT().Open(mock.Anything, true).Return(f.ws, nil).Once()
				closeErr := errors.New("cleanup failed")
				f.ws.EXPECT().Close().Return(closeErr).Once()
				if success {
					f.turn(func(_ context.Context, act func(domain.ToolCall) domain.ToolResult) (int, error) {
						require.False(t, act(domain.ToolCall{Name: "finish", Args: []byte(`{"summary":"done"}`)}).IsError)
						return 1, nil
					})
					f.ws.EXPECT().Keep(mock.Anything).Return("artifact", nil).Once()
				} else {
					f.conv.EXPECT().Turn(mock.Anything, mock.Anything).Return(0, domain.ErrSessionLost).Once()
				}
				res, err := f.submit(context.Background())
				require.ErrorIs(t, err, closeErr)
				if success {
					require.Equal(t, "artifact", res.Artifact)
				} else {
					require.ErrorIs(t, err, domain.ErrSessionLost)
				}
			})
		})
	}
}

func TestAgentOpenFailureCancelsActiveTurn(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newAgentFixture(t)
		f.preflight()
		startTurn := make(chan struct{})
		openErr := errors.New("open failed")
		f.workspaces.EXPECT().Open(mock.Anything, true).RunAndReturn(func(ctx context.Context, _ bool) (ports.Workspace, error) {
			select {
			case <-startTurn:
				return nil, openErr
			case <-ctx.Done():
				return nil, ctx.Err()
			}
		}).Once()
		f.turn(func(ctx context.Context, _ func(domain.ToolCall) domain.ToolResult) (int, error) {
			close(startTurn)
			<-ctx.Done()
			require.ErrorIs(t, context.Cause(ctx), openErr)
			return 0, domain.ErrModelTransient
		})
		start := time.Now()
		_, err := f.submit(context.Background())
		require.ErrorIs(t, err, openErr)
		require.Zero(t, time.Since(start), "Open failure should not wait for timeout or retry")
	})
}

func TestAgentClassifiesActionDeadline(t *testing.T) {
	for _, tc := range []struct {
		name          string
		actionTimeout time.Duration
		want, notWant error
	}{
		{"task expires", 5 * time.Second, domain.ErrAgentLimit, domain.ErrSessionLost},
		{"request expires", time.Second, domain.ErrSessionLost, domain.ErrAgentLimit},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				f := newAgentFixture(t)
				f.ready()
				f.a.Limits.Timeout = 3 * time.Second
				f.ws.EXPECT().Type(mock.Anything, "note").RunAndReturn(func(ctx context.Context, _ string) (domain.Observation, error) {
					request, cancel := context.WithTimeout(ctx, tc.actionTimeout)
					defer cancel()
					<-request.Done()
					return domain.Observation{}, errors.Join(domain.ErrSessionLost, request.Err())
				}).Once()
				f.turn(func(_ context.Context, act func(domain.ToolCall) domain.ToolResult) (int, error) {
					require.True(t, act(domain.ToolCall{Name: "type_text", Args: []byte(`{"text":"note"}`)}).IsError)
					return 1, nil
				})
				_, err := f.submit(context.Background())
				require.ErrorIs(t, err, tc.want)
				require.ErrorIs(t, err, context.DeadlineExceeded)
				require.NotErrorIs(t, err, tc.notWant)
			})
		})
	}
}

func TestAgentPreservesKeepCleanupFailureOnCancel(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newAgentFixture(t)
		f.ready()
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		cleanupErr := errors.New("staging cleanup failed")
		f.turn(func(_ context.Context, act func(domain.ToolCall) domain.ToolResult) (int, error) {
			require.False(t, act(domain.ToolCall{Name: "finish", Args: []byte(`{"summary":"done"}`)}).IsError)
			return 1, nil
		})
		f.ws.EXPECT().Keep(mock.Anything).RunAndReturn(func(ctx context.Context) (string, error) {
			cancel()
			return "", errors.Join(ctx.Err(), cleanupErr)
		}).Once()

		res, err := f.submit(ctx)
		require.Empty(t, res)
		require.ErrorIs(t, err, domain.ErrCanceled)
		require.ErrorIs(t, err, cleanupErr)
	})
}
