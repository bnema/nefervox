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
				a := &Agent{Planner: portsmocks.NewMockPlanner(t), Modes: map[domain.CommandMode]ports.Executors{domain.ModeHeadless: portsmocks.NewMockExecutors(t)}}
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
		workspaces := portsmocks.NewMockExecutors(t)
		conv := portsmocks.NewMockPlanConversation(t)
		ws := portsmocks.NewMockExecutor(t)
		ws.EXPECT().Authorize(mock.Anything).Return("", false).Maybe()
		a := &Agent{Planner: planner, Modes: map[domain.CommandMode]ports.Executors{domain.ModeHeadless: workspaces}}

		const transcript = "Write a note"
		const artifact = "/results/note"
		var sequence []string // Only the Submit goroutine records these events.
		planner.EXPECT().Check().RunAndReturn(func() (bool, error) {
			sequence = append(sequence, "planner check")
			return false, nil
		}).Once()
		workspaces.EXPECT().Check().RunAndReturn(func() error {
			sequence = append(sequence, "workspace check")
			return nil
		}).Once()
		set := domain.EditorTools()
		workspaces.EXPECT().Tools().Return(set).Once()
		workspaces.EXPECT().Open(mock.Anything, false).RunAndReturn(func(context.Context, bool) (ports.Executor, error) {
			sequence = append(sequence, "open")
			return ws, nil
		}).Once()
		ws.EXPECT().Lost().Return(nil).Once()
		ws.EXPECT().Vision().Return(true).Maybe() // asked only when the planner has vision
		ws.EXPECT().Brief().Return("editor brief").Once()
		planner.EXPECT().Begin(planMatches(transcript, "editor brief", false, set)).RunAndReturn(func(req domain.PlanRequest) ports.PlanConversation {
			require.Empty(t, req.History)
			sequence = append(sequence, "begin")
			return conv
		}).Once()
		for _, tc := range []struct {
			action      domain.Action
			event, text string
		}{
			{domain.Action{Tool: domain.ToolTypeText, Text: "Note"}, "type", "ok: editor focused, 1 window(s)"},
			{domain.Action{Tool: domain.ToolPressKey, Key: "Return"}, "key", "ok: editor focused, 1 window(s)"},
			{domain.Action{Tool: domain.ToolReadDocument}, "document", "Note\n"},
		} {
			ws.EXPECT().Run(mock.Anything, tc.action).RunAndReturn(func(context.Context, domain.Action) (domain.ToolResult, error) {
				sequence = append(sequence, tc.event)
				return domain.ToolResult{Text: tc.text}, nil
			}).Once()
		}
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
		require.Equal(t, []string{"planner check", "workspace check", "open", "begin", "turn 1", "type", "key", "document", "turn 2", "keep", "close"}, sequence)
		require.Equal(t, domain.CommandResult{Summary: "Note written", Artifact: artifact}, res)
	})
}

func planMatches(text, brief string, vision bool, set domain.ToolSet) any {
	return mock.MatchedBy(func(r domain.PlanRequest) bool {
		return r.Text == text && r.Brief == brief && r.Vision == vision && r.Tools.Name == set.Name && r.Tools.System(vision) == set.System(vision) && r.Tools.Limits == set.Limits
	})
}

type agentFixture struct {
	set        domain.ToolSet
	lost       <-chan struct{}
	mode       domain.CommandMode
	a          Agent
	planner    *portsmocks.MockPlanner
	workspaces *portsmocks.MockExecutors
	conv       *portsmocks.MockPlanConversation
	ws         *portsmocks.MockExecutor
}

func newAgentFixture(t *testing.T) *agentFixture {
	f := &agentFixture{set: domain.EditorTools(), mode: domain.ModeHeadless, planner: portsmocks.NewMockPlanner(t), workspaces: portsmocks.NewMockExecutors(t), conv: portsmocks.NewMockPlanConversation(t), ws: portsmocks.NewMockExecutor(t)}
	f.ws.EXPECT().Authorize(mock.MatchedBy(func(a domain.Action) bool { return f.mode == domain.ModeHeadless || !domain.IsHand(a.Tool) })).Return("", false).Maybe()
	f.a = Agent{Planner: f.planner, Modes: map[domain.CommandMode]ports.Executors{domain.ModeHeadless: f.workspaces}}
	return f
}

func (f *agentFixture) preflight() {
	f.planner.EXPECT().Check().Return(true, nil).Once()
	f.workspaces.EXPECT().Check().Return(nil).Once()
	f.workspaces.EXPECT().Tools().Return(f.set).Once()
}

func (f *agentFixture) ready() {
	f.preflight()
	f.workspaces.EXPECT().Open(mock.Anything, true).Return(f.ws, nil).Once()
	f.ws.EXPECT().Close().Return(nil).Once()
	f.begin()
}

func (f *agentFixture) begin() {
	f.ws.EXPECT().Lost().Return(f.lost).Once()
	f.ws.EXPECT().Vision().Return(true).Once()
	f.ws.EXPECT().Brief().Return("brief").Once()
	f.planner.EXPECT().Begin(planMatches("request", "brief", true, f.set)).Return(f.conv).Once()
}

func (f *agentFixture) turn(run func(context.Context, func(domain.ToolCall) domain.ToolResult) (int, error)) {
	f.conv.EXPECT().Turn(mock.Anything, mock.Anything).RunAndReturn(run).Once()
}

func (f *agentFixture) submit(ctx context.Context) (domain.CommandResult, error) {
	return f.a.Submit(ctx, f.mode, "request")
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
	focused := domain.ToolResult{Text: "ok: editor focused, 1 window(s)"}
	typeNote := domain.Action{Tool: domain.ToolTypeText, Text: "note"}
	for _, tc := range []struct {
		name  string
		want  error
		setup func(*testing.T, *agentFixture, context.CancelFunc)
	}{
		{"open fails", domain.ErrCapabilityMissing, func(t *testing.T, f *agentFixture, _ context.CancelFunc) {
			f.preflight()
			f.workspaces.EXPECT().Open(mock.Anything, true).Return(nil, domain.ErrCapabilityMissing).Once()
		}},
		{"session lost", domain.ErrSessionLost, func(t *testing.T, f *agentFixture, _ context.CancelFunc) {
			f.ready()
			n := 0
			f.ws.EXPECT().Run(mock.Anything, typeNote).RunAndReturn(func(context.Context, domain.Action) (domain.ToolResult, error) {
				n++
				if n == 1 {
					return focused, nil
				}
				return domain.ToolResult{}, domain.ErrSessionLost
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
			f.ws.EXPECT().Run(mock.Anything, domain.Action{Tool: domain.ToolTypeText, Text: "note"}).RunAndReturn(func(ctx context.Context, _ domain.Action) (domain.ToolResult, error) {
				cancel()
				return domain.ToolResult{}, ctx.Err()
			}).Once()
			f.turn(func(_ context.Context, act actFunc) (int, error) {
				require.True(t, act(call).IsError)
				require.Equal(t, "not executed", act(call).Text)
				return 2, nil
			})
		}},
		{"deadline", domain.ErrAgentLimit, func(t *testing.T, f *agentFixture, _ context.CancelFunc) {
			f.ready()
			f.a.Timeouts = map[domain.CommandMode]time.Duration{f.mode: 5 * time.Second}
			f.turn(func(ctx context.Context, _ actFunc) (int, error) {
				start := time.Now()
				<-ctx.Done()
				require.Equal(t, 5*time.Second, time.Since(start))
				return 0, ctx.Err()
			})
		}},
		{"three errors", domain.ErrAgentLimit, func(t *testing.T, f *agentFixture, _ context.CancelFunc) {
			f.ready()
			f.ws.EXPECT().Run(mock.Anything, typeNote).Return(domain.ToolResult{}, domain.ErrActionFailed).Times(3)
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
			f.ws.EXPECT().Run(mock.Anything, typeNote).RunAndReturn(func(context.Context, domain.Action) (domain.ToolResult, error) {
				n++
				if n == 3 {
					return focused, nil
				}
				return domain.ToolResult{}, domain.ErrActionFailed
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
			f.ws.EXPECT().Run(mock.Anything, typeNote).Return(domain.ToolResult{}, domain.ErrActionUncertain).Once()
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
			f.set.Limits.MaxActions = 1
			f.ready()
			f.ws.EXPECT().Run(mock.Anything, typeNote).Return(focused, nil).Once()
			f.turn(func(_ context.Context, act actFunc) (int, error) {
				require.False(t, act(call).IsError)
				require.True(t, act(call).IsError)
				return 2, nil
			})
		}},
		{"shot limit", domain.ErrAgentLimit, func(t *testing.T, f *agentFixture, _ context.CancelFunc) {
			f.set.Limits.MaxShots = 1
			f.ready()
			f.ws.EXPECT().Run(mock.Anything, domain.Action{Tool: domain.ToolLook}).Return(domain.ToolResult{Text: "screenshot attached", Image: []byte("PNG")}, nil).Once()
			f.turn(func(_ context.Context, act actFunc) (int, error) {
				require.Equal(t, domain.ToolResult{CallID: "look", Text: "screenshot attached", Image: []byte("PNG")}, act(look))
				require.True(t, act(look).IsError)
				return 2, nil
			})
		}},
		{"turn limit", domain.ErrAgentLimit, func(t *testing.T, f *agentFixture, _ context.CancelFunc) {
			f.set.Limits.MaxTurns = 1
			f.ready()
			f.ws.EXPECT().Run(mock.Anything, typeNote).Return(focused, nil).Once()
			f.turn(func(_ context.Context, act actFunc) (int, error) { require.False(t, act(call).IsError); return 1, nil })
		}},
		{"transient retried once", domain.ErrModelTransient, func(t *testing.T, f *agentFixture, _ context.CancelFunc) {
			f.set.Limits.MaxTurns = 1
			f.ready()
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
			f.ws.EXPECT().Run(mock.Anything, typeNote).Return(focused, nil).Once()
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
			f.ws.EXPECT().Run(mock.Anything, typeNote).Return(domain.ToolResult{}, domain.ErrUnexpectedState).Once()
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

func TestAgentClosesExecutorThatArrivesAfterDeadline(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newAgentFixture(t)
		f.preflight()
		f.a.Timeouts = map[domain.CommandMode]time.Duration{f.mode: time.Second}
		// Simulate Open handing back a workspace concurrently with cancellation.
		f.workspaces.EXPECT().Open(mock.Anything, true).RunAndReturn(func(ctx context.Context, _ bool) (ports.Executor, error) {
			<-ctx.Done()
			return f.ws, nil
		}).Once()
		f.ws.EXPECT().Close().Return(nil).Once()

		res, err := f.submit(context.Background())
		require.ErrorIs(t, err, domain.ErrAgentLimit)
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
				f.begin()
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
				f.a.Timeouts = map[domain.CommandMode]time.Duration{f.mode: 3 * time.Second}
				f.ws.EXPECT().Run(mock.Anything, domain.Action{Tool: domain.ToolTypeText, Text: "note"}).RunAndReturn(func(ctx context.Context, _ domain.Action) (domain.ToolResult, error) {
					request, cancel := context.WithTimeout(ctx, tc.actionTimeout)
					defer cancel()
					<-request.Done()
					return domain.ToolResult{}, errors.Join(domain.ErrSessionLost, request.Err())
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

func TestAgentConfirmation(t *testing.T) {
	for _, tc := range []struct {
		name                string
		confirmer, accepted bool
	}{
		{"accepted", true, true},
		{"declined", true, false},
		{"no confirmer", false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newAgentFixture(t)
			f.mode, f.set = domain.ModeDesktop, domain.DesktopTools()
			f.a.Modes = map[domain.CommandMode]ports.Executors{f.mode: f.workspaces}
			// Even a single counted denial would exhaust this budget.
			f.set.Limits.MaxToolErrors = 1
			f.ready()
			action := domain.Action{Tool: domain.ToolCloseWindow, Window: 42}
			if tc.confirmer {
				c := portsmocks.NewMockConfirmer(t)
				f.a.Confirm = c
				f.ws.EXPECT().Prompt(action).Return("Close editor?").Once()
				paused := f.ws.EXPECT().Pause().Return().Once()
				confirmed := c.EXPECT().Confirm(mock.Anything, domain.ConfirmRequest{Prompt: "Close editor?"}).Return(tc.accepted, nil).Once().NotBefore(paused)
				resumed := f.ws.EXPECT().Resume().Return().Once().NotBefore(confirmed)
				if tc.accepted {
					f.ws.EXPECT().Run(mock.Anything, action).Return(domain.ToolResult{Text: "closed"}, nil).Once().NotBefore(resumed)
				}
			}
			f.turn(func(_ context.Context, act func(domain.ToolCall) domain.ToolResult) (int, error) {
				got := act(domain.ToolCall{ID: "close", Name: "close_window", Args: []byte(`{"window":42}`)})
				want := domain.ToolResult{CallID: "close", Text: "closed"}
				if !tc.accepted {
					want.Text, want.IsError = domain.ErrDeclined.Error(), true
				}
				require.Equal(t, want, got)
				require.False(t, act(domain.ToolCall{Name: "finish", Args: []byte(`{"summary":"done","title":"Completed"}`)}).IsError)
				return 2, nil
			})
			f.ws.EXPECT().Keep(mock.Anything).Return("", nil).Once()
			got, err := f.submit(t.Context())
			require.NoError(t, err)
			require.Equal(t, domain.CommandResult{Summary: "done", Title: "Completed", Report: true}, got)
		})
	}
}

func TestAgentDeclineStandsForTheCommand(t *testing.T) {
	f := newAgentFixture(t)
	f.mode, f.set = domain.ModeDesktop, domain.DesktopTools()
	f.a.Modes = map[domain.CommandMode]ports.Executors{f.mode: f.workspaces}
	f.ready()
	c := portsmocks.NewMockConfirmer(t)
	f.a.Confirm = c
	first := domain.Action{Tool: domain.ToolCloseWindow, Window: 42}
	// Only the first close is prompted; the mocks fail on a second prompt.
	f.ws.EXPECT().Prompt(first).Return("Close editor?").Once()
	f.ws.EXPECT().Pause().Return().Once()
	c.EXPECT().Confirm(mock.Anything, domain.ConfirmRequest{Prompt: "Close editor?"}).Return(false, nil).Once()
	f.ws.EXPECT().Resume().Return().Once()
	f.turn(func(_ context.Context, act func(domain.ToolCall) domain.ToolResult) (int, error) {
		got := act(domain.ToolCall{ID: "a", Name: "close_window", Args: []byte(`{"window":42}`)})
		require.Equal(t, domain.ToolResult{CallID: "a", Text: domain.ErrDeclined.Error(), IsError: true}, got)
		got = act(domain.ToolCall{ID: "b", Name: "close_window", Args: []byte(`{"window":43}`)})
		require.Equal(t, domain.ToolResult{CallID: "b", Text: errDeclinedEarlier.Error(), IsError: true}, got)
		require.Contains(t, got.Text, "earlier action in this command was declined")
		require.False(t, act(domain.ToolCall{Name: "finish", Args: []byte(`{"summary":"done","title":"Completed"}`)}).IsError)
		return 3, nil
	})
	f.ws.EXPECT().Keep(mock.Anything).Return("", nil).Once()
	got, err := f.submit(t.Context())
	require.NoError(t, err)
	require.Equal(t, "done", got.Summary)
}

func TestAgentLimitStopsBeforeConfirmation(t *testing.T) {
	f := newAgentFixture(t)
	f.mode, f.set = domain.ModeDesktop, domain.DesktopTools()
	f.set.Limits.MaxActions = 1
	f.a.Modes = map[domain.CommandMode]ports.Executors{f.mode: f.workspaces}
	f.ready()
	// No Confirmer expectation and no Prompt/Pause: the mocks fail if the
	// agent asks about an action it could not run.
	f.a.Confirm = portsmocks.NewMockConfirmer(t)
	focus := domain.Action{Tool: domain.ToolFocusWindow, Window: 42}
	f.ws.EXPECT().Run(mock.Anything, focus).Return(domain.ToolResult{Text: "ok"}, nil).Once()
	f.turn(func(_ context.Context, act func(domain.ToolCall) domain.ToolResult) (int, error) {
		require.False(t, act(domain.ToolCall{Name: "focus_window", Args: []byte(`{"window":42}`)}).IsError)
		got := act(domain.ToolCall{ID: "close", Name: "close_window", Args: []byte(`{"window":42}`)})
		require.Equal(t, domain.ToolResult{CallID: "close", Text: domain.ErrAgentLimit.Error(), IsError: true}, got)
		return 2, nil
	})
	_, err := f.submit(t.Context())
	require.ErrorIs(t, err, domain.ErrAgentLimit)
}

func TestAgentExecutorLossCancelsActiveTurn(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newAgentFixture(t)
		lost := make(chan struct{})
		f.lost = lost
		f.ready()
		f.ws.EXPECT().LossErr().Return(domain.ErrUserTakeover).Once()
		startTurn := make(chan struct{})
		go func() {
			<-startTurn
			close(lost)
		}()
		f.turn(func(ctx context.Context, act func(domain.ToolCall) domain.ToolResult) (int, error) {
			close(startTurn)
			<-ctx.Done()
			require.ErrorIs(t, context.Cause(ctx), domain.ErrUserTakeover)
			got := act(domain.ToolCall{ID: "late", Name: "type_text", Args: []byte(`{"text":"note"}`)})
			require.Equal(t, domain.ToolResult{CallID: "late", Text: domain.ErrUserTakeover.Error(), IsError: true}, got)
			return 1, ctx.Err()
		})
		got, err := f.submit(context.Background())
		require.ErrorIs(t, err, domain.ErrUserTakeover)
		require.Empty(t, got)
	})
}

// An executor that cannot return images withholds every vision-only tool
// even when the planner supports them: valid calls are rejected before
// authorization or execution.
func TestAgentExecutorWithholdsVision(t *testing.T) {
	for _, tt := range []struct {
		tool domain.ToolName
		args string
	}{
		{domain.ToolLook, `{}`},
		{domain.ToolHighlight, `{"x":0,"y":0,"w":1,"h":1}`},
		{domain.ToolClick, `{"x":1,"y":2}`},
		{domain.ToolScroll, `{"x":1,"y":2,"dy":3}`},
		{domain.ToolTypeText, `{"text":"hello"}`},
		{domain.ToolPressKey, `{"keys":"ctrl+t"}`},
		{domain.ToolSteps, `{"actions":[{"tool":"focus_window","args":{"window":1}}]}`},
	} {
		t.Run(string(tt.tool), func(t *testing.T) {
			f := newAgentFixture(t)
			f.mode, f.set = domain.ModeDesktop, domain.DesktopTools()
			f.a.Modes = map[domain.CommandMode]ports.Executors{f.mode: f.workspaces}
			call := domain.ToolCall{ID: "call", Name: string(tt.tool), Args: []byte(tt.args)}
			_, err := f.set.Parse(call)
			require.NoError(t, err, "the call must be valid so only the tool set rejects it")
			f.preflight() // the planner reports vision
			f.workspaces.EXPECT().Open(mock.Anything, true).Return(f.ws, nil).Once()
			f.ws.EXPECT().Close().Return(nil).Once()
			f.ws.EXPECT().Lost().Return(nil).Once()
			f.ws.EXPECT().Vision().Return(false).Once()
			f.ws.EXPECT().Brief().Return("brief").Once()
			f.planner.EXPECT().Begin(planMatches("request", "brief", false, f.set)).RunAndReturn(func(req domain.PlanRequest) ports.PlanConversation {
				prompt := req.Tools.System(req.Vision)
				require.Contains(t, prompt, "Batch actions you can already decide in one reply.")
				require.Contains(t, prompt, "Call finish exactly once with a report")
				return f.conv
			}).Once()
			// No Authorize or Run expectation for the call: the mocks fail if it runs.
			f.turn(func(_ context.Context, act func(domain.ToolCall) domain.ToolResult) (int, error) {
				require.Equal(t, domain.ToolResult{CallID: "call", Text: domain.ErrBadToolCall.Error(), IsError: true}, act(call))
				require.False(t, act(domain.ToolCall{Name: "finish", Args: []byte(`{"summary":"done","title":"Completed"}`)}).IsError)
				return 2, nil
			})
			f.ws.EXPECT().Keep(mock.Anything).Return("", nil).Once()
			got, err := f.submit(t.Context())
			require.NoError(t, err)
			require.Equal(t, "done", got.Summary)
			f.ws.AssertNotCalled(t, "Authorize", mock.Anything)
		})
	}
}

// Calls batched in the declining turn were planned before the model saw the
// refusal: they are rejected without a prompt and without counting as tool
// errors, so the model still gets to summarize.
func TestAgentDeclineInBatchedTurnReachesFinish(t *testing.T) {
	f := newAgentFixture(t)
	f.mode, f.set = domain.ModeDesktop, domain.DesktopTools()
	f.a.Modes = map[domain.CommandMode]ports.Executors{f.mode: f.workspaces}
	f.ready()
	c := portsmocks.NewMockConfirmer(t)
	f.a.Confirm = c
	// Only the first close is prompted; the mocks fail on a second prompt.
	f.ws.EXPECT().Prompt(mock.Anything).Return("Close terminal?").Once()
	f.ws.EXPECT().Pause().Return().Once()
	c.EXPECT().Confirm(mock.Anything, domain.ConfirmRequest{Prompt: "Close terminal?"}).Return(false, nil).Once()
	f.ws.EXPECT().Resume().Return().Once()
	batch := f.set.Limits.MaxToolErrors + 1
	f.turn(func(ctx context.Context, act func(domain.ToolCall) domain.ToolResult) (int, error) {
		closeCall := domain.ToolCall{Name: "close_window", Args: []byte(`{"window":42}`)}
		require.Equal(t, domain.ErrDeclined.Error(), act(closeCall).Text)
		for range batch - 1 {
			got := act(closeCall)
			require.True(t, got.IsError)
			require.Equal(t, errDeclinedEarlier.Error(), got.Text)
		}
		require.NoError(t, ctx.Err(), "batched repeats are no tool errors")
		return batch, nil
	})
	f.turn(func(_ context.Context, act func(domain.ToolCall) domain.ToolResult) (int, error) {
		require.False(t, act(domain.ToolCall{Name: "finish", Args: []byte(`{"summary":"not confirmed","title":"Not confirmed"}`)}).IsError)
		return 1, nil
	})
	f.ws.EXPECT().Keep(mock.Anything).Return("", nil).Once()
	got, err := f.submit(t.Context())
	require.NoError(t, err)
	require.Equal(t, "not confirmed", got.Summary)
}

// Retrying a declined kind of action in a later turn counts as a tool error,
// so a model that keeps asking stops at MaxToolErrors.
func TestAgentRepeatedDeclineIsBounded(t *testing.T) {
	f := newAgentFixture(t)
	f.mode, f.set = domain.ModeDesktop, domain.DesktopTools()
	f.set.Limits.MaxToolErrors = 2
	f.a.Modes = map[domain.CommandMode]ports.Executors{f.mode: f.workspaces}
	f.ready()
	c := portsmocks.NewMockConfirmer(t)
	f.a.Confirm = c
	f.ws.EXPECT().Prompt(mock.Anything).Return("Close editor?").Once()
	f.ws.EXPECT().Pause().Return().Once()
	c.EXPECT().Confirm(mock.Anything, domain.ConfirmRequest{Prompt: "Close editor?"}).Return(false, nil).Once()
	f.ws.EXPECT().Resume().Return().Once()
	closeCall := domain.ToolCall{Name: "close_window", Args: []byte(`{"window":42}`)}
	f.turn(func(_ context.Context, act func(domain.ToolCall) domain.ToolResult) (int, error) {
		require.Equal(t, domain.ErrDeclined.Error(), act(closeCall).Text, "the decline itself is no error")
		return 1, nil
	})
	f.turn(func(ctx context.Context, act func(domain.ToolCall) domain.ToolResult) (int, error) {
		require.Equal(t, errDeclinedEarlier.Error(), act(closeCall).Text)
		require.NoError(t, ctx.Err(), "one tool error")
		require.Equal(t, errDeclinedEarlier.Error(), act(closeCall).Text)
		require.ErrorIs(t, ctx.Err(), context.Canceled, "MaxToolErrors reached")
		return 2, nil
	})
	_, err := f.submit(t.Context())
	require.ErrorIs(t, err, domain.ErrAgentLimit)
}

func TestAgentHandAuthorization(t *testing.T) {
	for _, tt := range []struct {
		name           string
		confirmer, yes bool
	}{
		{"accepted", true, true}, {"declined", true, false}, {"no confirmer", false, false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			f := newAgentFixture(t)
			f.mode, f.set = domain.ModeDesktop, domain.DesktopTools()
			f.a.Modes = map[domain.CommandMode]ports.Executors{f.mode: f.workspaces}
			f.ready()
			action := domain.Action{Tool: domain.ToolTypeText, Text: "hello"}
			const prompt = "Let the agent click and type in \"foot\"?"
			auth := f.ws.EXPECT().Authorize(action).Return(prompt, true).Once()
			if tt.confirmer {
				c := portsmocks.NewMockConfirmer(t)
				f.a.Confirm = c
				paused := f.ws.EXPECT().Pause().Return().Once().NotBefore(auth)
				confirmed := c.EXPECT().Confirm(mock.Anything, domain.ConfirmRequest{Prompt: prompt}).Return(tt.yes, nil).Once().NotBefore(paused)
				resumed := f.ws.EXPECT().Resume().Return().Once().NotBefore(confirmed)
				if tt.yes {
					granted := f.ws.EXPECT().Granted(action).Return().Once().NotBefore(resumed)
					f.ws.EXPECT().Run(mock.Anything, action).Return(domain.ToolResult{Text: "typed"}, nil).Once().NotBefore(granted)
				} else {
					f.ws.EXPECT().Authorize(domain.Action{Tool: domain.ToolPressKey, Keys: "return"}).Return(prompt, true).Once().NotBefore(resumed)
				}
			}
			f.turn(func(_ context.Context, act func(domain.ToolCall) domain.ToolResult) (int, error) {
				got := act(domain.ToolCall{ID: "hand", Name: "type_text", Args: []byte(`{"text":"hello"}`)})
				want := domain.ToolResult{CallID: "hand", Text: "typed"}
				if !tt.yes {
					want.Text, want.IsError = domain.ErrDeclined.Error(), true
				}
				require.Equal(t, want, got)
				calls := 2
				if tt.confirmer && !tt.yes {
					got = act(domain.ToolCall{ID: "later", Name: "press_key", Args: []byte(`{"keys":"return"}`)})
					require.Equal(t, domain.ToolResult{CallID: "later", Text: errDeclinedEarlier.Error(), IsError: true}, got)
					calls++
				}
				require.False(t, act(domain.ToolCall{Name: "finish", Args: []byte(`{"summary":"done","title":"Completed"}`)}).IsError)
				return calls, nil
			})
			f.ws.EXPECT().Keep(mock.Anything).Return("", nil).Once()
			_, err := f.submit(t.Context())
			require.NoError(t, err)
		})
	}
}

func TestAgentSteps(t *testing.T) {
	for _, tt := range []struct {
		name            string
		failure         error
		decline, budget bool
	}{
		{name: "all succeed"}, {name: "middle failure", failure: domain.ErrActionFailed},
		{name: "decline", decline: true}, {name: "abort", failure: domain.ErrStaleTarget},
		{name: "one budget charge", budget: true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			f := newAgentFixture(t)
			f.mode, f.set = domain.ModeDesktop, domain.DesktopTools()
			f.a.Modes = map[domain.CommandMode]ports.Executors{f.mode: f.workspaces}
			if tt.budget {
				f.set.Limits.MaxActions = 1
			}
			// A middle tool failure can consume only one of these two error slots.
			f.set.Limits.MaxToolErrors = 2
			f.ready()
			first := domain.Action{Tool: domain.ToolFocusWindow, Window: 1}
			hand := domain.Action{Tool: domain.ToolTypeText, Text: "hello"}
			last := domain.Action{Tool: domain.ToolToggleFullscreen, Window: 1}
			one := f.ws.EXPECT().Run(mock.Anything, first).Return(domain.ToolResult{Text: "ok: focused"}, nil).Once()
			auth := f.ws.EXPECT().Authorize(hand).Return("Approve?", tt.decline).Once().NotBefore(one)
			want := "1 ok: focused\n2 ok: typed\n3 ok: toggled"
			if tt.decline {
				c := portsmocks.NewMockConfirmer(t)
				f.a.Confirm = c
				pause := f.ws.EXPECT().Pause().Return().Once().NotBefore(auth)
				asked := c.EXPECT().Confirm(mock.Anything, domain.ConfirmRequest{Prompt: "Approve?"}).Return(false, nil).Once().NotBefore(pause)
				f.ws.EXPECT().Resume().Return().Once().NotBefore(asked)
				want = "1 ok: focused\n2 failed: " + domain.ErrDeclined.Error() + "\n3 not run"
			} else {
				two := f.ws.EXPECT().Run(mock.Anything, hand).Return(domain.ToolResult{Text: "typed"}, tt.failure).Once().NotBefore(auth)
				if tt.failure == nil {
					f.ws.EXPECT().Run(mock.Anything, last).Return(domain.ToolResult{Text: "toggled"}, nil).Once().NotBefore(two)
				} else {
					want = "1 ok: focused\n2 failed: " + tt.failure.Error() + "\n3 not run"
				}
			}
			var expected error
			switch {
			case tt.budget:
				expected = domain.ErrAgentLimit
			case tt.failure == domain.ErrStaleTarget:
				expected = tt.failure
			default:
				f.ws.EXPECT().Keep(mock.Anything).Return("", nil).Once()
			}
			f.turn(func(_ context.Context, act func(domain.ToolCall) domain.ToolResult) (int, error) {
				const args = `{"actions":[{"tool":"focus_window","args":{"window":1}},{"tool":"type_text","args":{"text":"hello"}},{"tool":"toggle_fullscreen","args":{"window":1}}]}`
				require.Equal(t, domain.ToolResult{CallID: "chain", Text: want, IsError: tt.failure != nil || tt.decline}, act(domain.ToolCall{ID: "chain", Name: "steps", Args: []byte(args)}))
				switch {
				case tt.budget:
					require.Equal(t, domain.ErrAgentLimit.Error(), act(domain.ToolCall{Name: "steps", Args: []byte(args)}).Text)
				case expected != nil:
					require.Equal(t, "not executed", act(domain.ToolCall{Name: "steps", Args: []byte(args)}).Text)
				default:
					require.False(t, act(domain.ToolCall{Name: "finish", Args: []byte(`{"summary":"done","title":"Completed"}`)}).IsError)
				}
				return 2, nil
			})
			_, err := f.submit(t.Context())
			require.ErrorIs(t, err, expected)
		})
	}
}

func TestAgentLaunchCatalog(t *testing.T) {
	for _, tc := range []struct {
		id      string
		allowed bool
	}{{"editor.desktop", true}, {"unknown.desktop", false}, {"Editor.desktop", false}} {
		t.Run(tc.id, func(t *testing.T) {
			const brief = "Apps you can launch:\neditor.desktop: Editor\n"
			f := newAgentFixture(t)
			f.mode, f.set = domain.ModeDesktop, domain.DesktopTools()
			f.a.Modes[f.mode] = f.workspaces
			ws := portsmocks.NewMockLaunchExecutor(t)
			f.preflight()
			f.workspaces.EXPECT().Open(mock.Anything, true).Return(ws, nil).Once()
			ws.EXPECT().Lost().Return(nil).Once()
			ws.EXPECT().Brief().Return(brief).Once()
			ws.EXPECT().Vision().Return(true).Once()
			ws.EXPECT().HasApp(tc.id).Return(tc.allowed).Once()
			ws.EXPECT().Keep(mock.Anything).Return("", nil).Once()
			ws.EXPECT().Close().Return(nil).Once()
			f.planner.EXPECT().Begin(planMatches("request", brief, true, f.set)).Return(f.conv).Once()
			action := domain.Action{Tool: domain.ToolLaunch, App: tc.id}
			if tc.allowed {
				ws.EXPECT().Authorize(action).Return("", false).Once()
				ws.EXPECT().Run(mock.Anything, action).Return(domain.ToolResult{Text: "launched"}, nil).Once()
			}
			f.turn(func(_ context.Context, act func(domain.ToolCall) domain.ToolResult) (int, error) {
				result := act(domain.ToolCall{ID: "launch", Name: "launch", Args: []byte(`{"app":"` + tc.id + `"}`)})
				if tc.allowed {
					require.Equal(t, "launched", result.Text)
					require.False(t, result.IsError)
				} else {
					require.True(t, result.IsError)
					require.Equal(t, domain.ErrBadToolCall.Error(), result.Text)
				}
				act(domain.ToolCall{Name: "finish", Args: []byte(`{"summary":"done","title":"Completed"}`)})
				return 2, nil
			})
			_, err := f.submit(context.Background())
			require.NoError(t, err)
			if !tc.allowed {
				ws.AssertNumberOfCalls(t, "Authorize", 0)
				ws.AssertNumberOfCalls(t, "Run", 0)
			}
		})
	}
}

func TestAgentModeTimeouts(t *testing.T) {
	for _, tc := range []struct {
		name     string
		mode     domain.CommandMode
		override bool
		want     time.Duration
	}{
		{"desktop default", domain.ModeDesktop, false, 10 * time.Minute},
		{"headless default", domain.ModeHeadless, false, 2 * time.Minute},
		{"desktop override", domain.ModeDesktop, true, 12 * time.Minute},
		{"headless override", domain.ModeHeadless, true, time.Minute},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				f := newAgentFixture(t)
				f.mode = tc.mode
				if tc.mode == domain.ModeDesktop {
					f.set = domain.DesktopTools()
				}
				f.a.Modes[tc.mode] = f.workspaces
				if tc.override {
					f.a.Timeouts = map[domain.CommandMode]time.Duration{
						domain.ModeDesktop: 12 * time.Minute, domain.ModeHeadless: time.Minute,
					}
				}
				f.ready()
				f.turn(func(ctx context.Context, _ func(domain.ToolCall) domain.ToolResult) (int, error) {
					start := time.Now()
					<-ctx.Done()
					require.Equal(t, tc.want, time.Since(start))
					return 0, ctx.Err()
				})
				_, err := f.submit(t.Context())
				require.ErrorIs(t, err, domain.ErrAgentLimit)
				require.ErrorIs(t, err, context.DeadlineExceeded)
			})
		})
	}
}

func TestAgentAskUser(t *testing.T) {
	for _, tc := range []struct {
		name           string
		hands          domain.HandMode
		yes, laterHand bool
		err            error
		text           string
	}{
		{"yes", domain.HandsConfirm, true, false, nil, "user answered yes"},
		{"no then hands confirm", domain.HandsConfirm, false, true, nil, "user answered no"},
		{"timeout", domain.HandsConfirm, false, false, domain.ErrQuestionTimedOut, "no answer (timed out): treat as no"},
		{"cancel", domain.HandsConfirm, false, false, context.Canceled, ""},
		{"yolo", domain.HandsYolo, true, false, nil, "user answered yes"},
		{"hands off", domain.HandsOff, false, false, nil, "user answered no"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newAgentFixture(t)
			f.mode, f.set = domain.ModeDesktop, domain.DesktopToolsFor(tc.hands)
			f.a.Modes[f.mode] = f.workspaces
			f.ready()
			c := portsmocks.NewMockConfirmer(t)
			f.a.Confirm = c
			paused := f.ws.EXPECT().Pause().Return().Once()
			asked := c.EXPECT().Confirm(mock.Anything, domain.ConfirmRequest{Prompt: "Proceed now?", Question: true}).Return(tc.yes, tc.err).Once().NotBefore(paused)
			resumed := f.ws.EXPECT().Resume().Return().Once().NotBefore(asked)
			if tc.laterHand {
				action := domain.Action{Tool: domain.ToolTypeText, Text: "hello"}
				auth := f.ws.EXPECT().Authorize(action).Return("Approve typing?", true).Once().NotBefore(resumed)
				paused := f.ws.EXPECT().Pause().Return().Once().NotBefore(auth)
				approved := c.EXPECT().Confirm(mock.Anything, domain.ConfirmRequest{Prompt: "Approve typing?"}).Return(true, nil).Once().NotBefore(paused)
				resumed := f.ws.EXPECT().Resume().Return().Once().NotBefore(approved)
				granted := f.ws.EXPECT().Granted(action).Return().Once().NotBefore(resumed)
				f.ws.EXPECT().Run(mock.Anything, action).Return(domain.ToolResult{Text: "typed"}, nil).Once().NotBefore(granted)
			}
			f.turn(func(_ context.Context, act func(domain.ToolCall) domain.ToolResult) (int, error) {
				got := act(domain.ToolCall{ID: "question", Name: "ask_user", Args: []byte(`{"question":" Proceed\n  now? "}`)})
				if tc.err == context.Canceled {
					require.True(t, got.IsError)
					return 1, nil
				}
				require.Equal(t, domain.ToolResult{CallID: "question", Text: tc.text}, got)
				calls := 2
				if tc.laterHand {
					require.Equal(t, "typed", act(domain.ToolCall{Name: "type_text", Args: []byte(`{"text":"hello"}`)}).Text)
					calls++
				}
				require.False(t, act(domain.ToolCall{Name: "finish", Args: []byte(`{"summary":"done","title":"Completed"}`)}).IsError)
				return calls, nil
			})
			if tc.err != context.Canceled {
				f.ws.EXPECT().Keep(mock.Anything).Return("", nil).Once()
			}
			_, err := f.submit(t.Context())
			if tc.err == context.Canceled {
				require.ErrorIs(t, err, context.Canceled)
			} else {
				require.NoError(t, err)
			}
		})
	}
}

func TestAgentDesktopBudgetBoundaries(t *testing.T) {
	question := domain.ToolCall{Name: "ask_user", Args: []byte(`{"question":"Proceed?"}`)}
	look := domain.ToolCall{Name: "look", Args: []byte(`{}`)}
	zoom := domain.ToolCall{Name: "zoom", Args: []byte(`{"x":0,"y":0,"w":1,"h":1}`)}
	for _, tc := range []struct {
		name           string
		first, blocked domain.ToolCall
		actions, shots int
	}{
		{"question consumes action", question, look, 1, 2},
		{"look blocks zoom", look, zoom, 2, 1},
		{"zoom blocks look", zoom, look, 2, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newAgentFixture(t)
			f.mode, f.set = domain.ModeDesktop, domain.DesktopTools()
			f.a.Modes[f.mode] = f.workspaces
			f.set.Limits.MaxActions, f.set.Limits.MaxShots = tc.actions, tc.shots
			f.ready()
			if tc.first.Name == "ask_user" {
				c := portsmocks.NewMockConfirmer(t)
				f.a.Confirm = c
				paused := f.ws.EXPECT().Pause().Return().Once()
				asked := c.EXPECT().Confirm(mock.Anything, domain.ConfirmRequest{Prompt: "Proceed?", Question: true}).Return(true, nil).Once().NotBefore(paused)
				f.ws.EXPECT().Resume().Return().Once().NotBefore(asked)
			} else {
				action, err := f.set.Parse(tc.first)
				require.NoError(t, err)
				f.ws.EXPECT().Run(mock.Anything, action).Return(domain.ToolResult{Text: "captured"}, nil).Once()
			}
			f.turn(func(_ context.Context, act func(domain.ToolCall) domain.ToolResult) (int, error) {
				require.False(t, act(tc.first).IsError)
				require.Equal(t, domain.ToolResult{Text: domain.ErrAgentLimit.Error(), IsError: true}, act(tc.blocked))
				return 2, nil
			})
			_, err := f.submit(t.Context())
			require.ErrorIs(t, err, domain.ErrAgentLimit)
		})
	}
}

func TestAgentQuestionYesGrantsNothing(t *testing.T) {
	for _, tc := range []struct {
		name    string
		approve bool
	}{
		{"separate approvals accepted", true},
		{"launch approval refused", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newAgentFixture(t)
			f.mode, f.set = domain.ModeDesktop, domain.DesktopTools()
			f.a.Modes[f.mode] = f.workspaces
			f.preflight()
			ws := portsmocks.NewMockLaunchExecutor(t)
			f.workspaces.EXPECT().Open(mock.Anything, true).Return(ws, nil).Once()
			ws.EXPECT().Lost().Return(nil).Once()
			ws.EXPECT().Brief().Return("brief").Once()
			ws.EXPECT().Vision().Return(true).Once()
			ws.EXPECT().Keep(mock.Anything).Return("", nil).Once()
			ws.EXPECT().Close().Return(nil).Once()
			f.planner.EXPECT().Begin(planMatches("request", "brief", true, f.set)).Return(f.conv).Once()
			c := portsmocks.NewMockConfirmer(t)
			f.a.Confirm = c
			paused := ws.EXPECT().Pause().Return().Once()
			asked := c.EXPECT().Confirm(mock.Anything, domain.ConfirmRequest{Prompt: "Proceed?", Question: true}).Return(true, nil).Once().NotBefore(paused)
			resumed := ws.EXPECT().Resume().Return().Once().NotBefore(asked)
			hand := domain.Action{Tool: domain.ToolTypeText, Text: "hello"}
			handAuth := ws.EXPECT().Authorize(hand).Return("Approve typing?", true).Once().NotBefore(resumed)
			paused = ws.EXPECT().Pause().Return().Once().NotBefore(handAuth)
			asked = c.EXPECT().Confirm(mock.Anything, domain.ConfirmRequest{Prompt: "Approve typing?"}).Return(true, nil).Once().NotBefore(paused)
			resumed = ws.EXPECT().Resume().Return().Once().NotBefore(asked)
			granted := ws.EXPECT().Granted(hand).Return().Once().NotBefore(resumed)
			typed := ws.EXPECT().Run(mock.Anything, hand).Return(domain.ToolResult{Text: "typed"}, nil).Once().NotBefore(granted)
			launch := domain.Action{Tool: domain.ToolLaunch, App: "editor.desktop"}
			listed := ws.EXPECT().HasApp(launch.App).Return(true).Once().NotBefore(typed)
			launchAuth := ws.EXPECT().Authorize(launch).Return("Approve launch?", true).Once().NotBefore(listed)
			paused = ws.EXPECT().Pause().Return().Once().NotBefore(launchAuth)
			asked = c.EXPECT().Confirm(mock.Anything, domain.ConfirmRequest{Prompt: "Approve launch?"}).Return(tc.approve, nil).Once().NotBefore(paused)
			resumed = ws.EXPECT().Resume().Return().Once().NotBefore(asked)
			want := domain.ToolResult{Text: domain.ErrDeclined.Error(), IsError: true}
			if tc.approve {
				want = domain.ToolResult{Text: "launched"}
				granted = ws.EXPECT().Granted(launch).Return().Once().NotBefore(resumed)
				ws.EXPECT().Run(mock.Anything, launch).Return(want, nil).Once().NotBefore(granted)
			}
			f.turn(func(_ context.Context, act func(domain.ToolCall) domain.ToolResult) (int, error) {
				require.Equal(t, domain.ToolResult{Text: "user answered yes"}, act(domain.ToolCall{Name: "ask_user", Args: []byte(`{"question":"Proceed?"}`)}))
				require.Equal(t, domain.ToolResult{Text: "typed"}, act(domain.ToolCall{Name: "type_text", Args: []byte(`{"text":"hello"}`)}))
				require.Equal(t, want, act(domain.ToolCall{Name: "launch", Args: []byte(`{"app":"editor.desktop"}`)}))
				require.False(t, act(domain.ToolCall{Name: "finish", Args: []byte(`{"summary":"done","title":"Completed"}`)}).IsError)
				return 4, nil
			})
			_, err := f.submit(t.Context())
			require.NoError(t, err)
		})
	}
}
