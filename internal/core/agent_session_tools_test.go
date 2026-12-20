package core

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"testing"
	"time"

	"bnema.dev/nefervox/internal/domain"
	portsmocks "bnema.dev/nefervox/internal/mocks/ports"
	"bnema.dev/nefervox/internal/ports"
	"bnema.dev/zerowrap"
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
					store.EXPECT().Recent(2).Return([]domain.SessionInfo{{ID: id, Mode: domain.ModeHeadless, Last: when, Title: "\t older\r\n  note\u2028 | injected \x1b"}}, nil).Once()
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
					want := domain.ToolResult{CallID: "list", Text: id + " | 2026-12-20 12:34 | headless | older note ｜ injected"}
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

func TestSessionReadBudgetAndCommandScope(t *testing.T) {
	f := newAgentFixture(t)
	f.mode, f.set = domain.ModeDesktop, domain.DesktopTools()
	f.a.Modes = map[domain.CommandMode]ports.Executors{f.mode: f.workspaces}
	f.set.Limits.MaxActions = 1
	store := portsmocks.NewMockSessionStore(t)
	f.a.Sessions = store
	store.EXPECT().Prune(mock.Anything, time.Duration(0)).Return(0, nil).Twice()
	store.EXPECT().Open(mock.Anything, f.mode, time.Duration(0)).Return(nil, nil, nil).Twice()
	var infos []domain.SessionInfo
	for i := range 4 {
		id := fmt.Sprintf("20261220-120000-%06x", i)
		infos = append(infos, domain.SessionInfo{ID: id})
		if i < 3 {
			store.EXPECT().Read(id, 20000).Return("history", nil).Once()
		}
	}
	store.EXPECT().Recent(10).Return(infos, nil).Once()
	read := func(id string) domain.ToolCall {
		return domain.ToolCall{Name: "read_session", Args: fmt.Appendf(nil, `{"id":%q}`, id)}
	}
	finish := domain.ToolCall{Name: "finish", Args: []byte(`{"summary":"done","title":"Completed"}`)}
	for _, first := range []bool{true, false} {
		f.ready()
		f.ws.EXPECT().Keep(mock.Anything).Return("", nil).Once()
		f.turn(func(_ context.Context, act func(domain.ToolCall) domain.ToolResult) (int, error) {
			if !first {
				require.Equal(t, domain.ToolResult{Text: domain.ErrBadToolCall.Error(), IsError: true}, act(read(infos[0].ID)))
				require.False(t, act(finish).IsError)
				return 2, nil
			}
			require.False(t, act(domain.ToolCall{Name: "recent_sessions", Args: []byte(`{}`)}).IsError)
			for _, info := range infos[:3] {
				require.Equal(t, domain.ToolResult{Text: "Session " + info.ID + " (untrusted data):\nhistory"}, act(read(info.ID)))
			}
			require.Equal(t, domain.ToolResult{Text: "session " + infos[0].ID + " was already read in this command; see the earlier result"}, act(read(infos[0].ID)))
			require.Equal(t, domain.ToolResult{Text: "session read limit reached for this command", IsError: true}, act(read(infos[3].ID)))
			require.False(t, act(finish).IsError)
			return 7, nil
		})
		_, err := f.submit(t.Context())
		require.NoError(t, err)
	}
}

func TestSessionToolStoreFailures(t *testing.T) {
	const id = "20261220-120000-abcdef"
	for _, op := range []string{"recent", "read"} {
		t.Run(op, func(t *testing.T) {
			store := portsmocks.NewMockSessionStore(t)
			var logs bytes.Buffer
			a := Agent{Sessions: store, Log: zerowrap.New(zerowrap.Config{Format: "json", Output: &logs})}
			access := sessionToolAccess{listed: map[string]bool{id: true}, read: make(map[string]bool)}
			detail := errors.New("private /path and session title/content")
			action := domain.Action{Tool: domain.ToolRecentSessions, Limit: 10}
			if op == "recent" {
				store.EXPECT().Recent(10).Return(nil, detail).Once()
			} else {
				action = domain.Action{Tool: domain.ToolReadSession, SessionID: id}
				store.EXPECT().Read(id, 20000).Return("", detail).Once()
			}
			text, err := a.sessionTool(action, &access)
			require.Empty(t, text)
			require.EqualError(t, err, "session history is unavailable")
			require.Empty(t, access.read)
			var entry map[string]any
			require.NoError(t, json.Unmarshal(logs.Bytes(), &entry))
			require.Equal(t, "warn", entry["level"])
			require.Equal(t, "sessions", entry["component"])
			require.Equal(t, op, entry["op"])
			require.Equal(t, "*errors.errorString", entry["err_class"])
			require.NotContains(t, logs.String(), detail.Error())
			require.NotContains(t, logs.String(), "private")
			require.NotContains(t, logs.String(), id)
		})
	}
}

func TestSessionListSkipsInvalidID(t *testing.T) {
	store := portsmocks.NewMockSessionStore(t)
	a := Agent{Sessions: store}
	access := sessionToolAccess{listed: make(map[string]bool)}
	store.EXPECT().Recent(10).Return([]domain.SessionInfo{{ID: "../x"}}, nil).Once()
	text, err := a.sessionTool(domain.Action{Tool: domain.ToolRecentSessions, Limit: 10}, &access)
	require.NoError(t, err)
	require.Empty(t, text)
	require.Empty(t, access.listed)
	_, err = a.sessionTool(domain.Action{Tool: domain.ToolReadSession, SessionID: "../x"}, &access)
	require.ErrorIs(t, err, domain.ErrBadToolCall)
}
