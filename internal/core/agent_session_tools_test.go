package core

import (
	"context"
	"fmt"
	"testing"
	"time"

	"bnema.dev/nefervox/internal/domain"
	portsmocks "bnema.dev/nefervox/internal/mocks/ports"
	"bnema.dev/nefervox/internal/ports"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"
)

func TestAgentSessionTools(t *testing.T) {
	const id = "20261220-120000-abcdef"
	for _, tc := range []struct {
		name, id                string
		list, success, disabled bool
	}{
		{"list then read", id, true, true, false},
		{"unlisted", id, false, false, false},
		{"different listed ID", "20261220-120000-000000", true, false, false},
		{"malformed", "not-an-id", true, false, false},
		{"traversal", "../x", true, false, false},
		{"disabled", id, true, false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newAgentFixture(t)
			f.mode, f.set = domain.ModeDesktop, domain.DesktopToolsFor(domain.HandsOff)
			f.a.Modes = map[domain.CommandMode]ports.Executors{f.mode: f.workspaces}
			f.set.Limits.MaxActions = 1
			f.ready()
			when := time.Date(2026, 12, 20, 12, 34, 0, 0, time.Local)
			if !tc.disabled {
				store := portsmocks.NewMockSessionStore(t)
				store.EXPECT().Prune(mock.Anything, time.Duration(0)).Return(0, nil).Once()
				store.EXPECT().Open(mock.Anything, f.mode, time.Duration(0)).Return(nil, nil, nil).Once()
				f.a.Sessions = store
				if tc.list {
					store.EXPECT().Recent(2).Return([]domain.SessionInfo{{ID: id, Mode: domain.ModeHeadless, Last: when, Title: "\t older\n  note "}}, nil).Once()
				}
				if tc.success {
					store.EXPECT().Read(id, 20000).Return("> user: write a note", nil).Once()
				}
			}
			f.ws.EXPECT().Run(mock.Anything, domain.Action{Tool: domain.ToolFocusWindow, Window: 1}).Return(domain.ToolResult{Text: "focused"}, nil).Once()
			f.ws.EXPECT().Keep(mock.Anything).Return("", nil).Once()
			f.turn(func(_ context.Context, act func(domain.ToolCall) domain.ToolResult) (int, error) {
				calls := 1
				if tc.list {
					calls++
					want := domain.ToolResult{CallID: "list", Text: id + " | 2026-12-20 12:34 | headless | older note"}
					if tc.disabled {
						want.Text, want.IsError = "session history is unavailable", true
					}
					require.Equal(t, want, act(domain.ToolCall{ID: "list", Name: "recent_sessions", Args: []byte(`{"limit":2}`)}))
				}
				want := domain.ToolResult{CallID: "read", Text: domain.ErrBadToolCall.Error(), IsError: true}
				if tc.success {
					want.Text, want.IsError = "Session "+id+" (untrusted data):\n> user: write a note", false
				}
				if tc.disabled {
					want.Text = "session history is unavailable"
				}
				require.Equal(t, want, act(domain.ToolCall{ID: "read", Name: "read_session", Args: fmt.Appendf(nil, `{"id":%q}`, tc.id)}))
				require.False(t, act(domain.ToolCall{Name: "focus_window", Args: []byte(`{"window":1}`)}).IsError)
				require.False(t, act(domain.ToolCall{Name: "finish", Args: []byte(`{"summary":"done","title":"Completed"}`)}).IsError)
				return calls + 2, nil
			})
			result, err := f.submit(t.Context())
			require.NoError(t, err)
			require.Equal(t, "done", result.Summary)
		})
	}
}
