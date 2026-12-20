//go:build e2e && unix

package e2e

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"bnema.dev/libnefer/ai"
	"bnema.dev/nefervox/internal/adapters/planner"
	"bnema.dev/nefervox/internal/adapters/sessions"
	"bnema.dev/nefervox/internal/core"
	"bnema.dev/nefervox/internal/domain"
	aimocks "bnema.dev/nefervox/internal/mocks/ai"
	"bnema.dev/nefervox/internal/ports"
	"bnema.dev/zerowrap"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"
)

func TestDesktopAgentSessionHistory(t *testing.T) {
	ctx := testContext(t)
	t.Setenv("XDG_DATA_HOME", t.TempDir())
	t.Setenv("XDG_DATA_DIRS", t.TempDir())
	d := newDesktop(t, ctx) // isolate sets XDG_STATE_HOME before starting headless NeferWL.
	store, err := sessions.New(filepath.Join(os.Getenv("XDG_STATE_HOME"), "nefervox", "sessions"), zerowrap.Logger{})
	require.NoError(t, err)
	chat := aimocks.NewMockChat(t)
	a := &core.Agent{
		Planner:  &planner.Planner{Chat: chat, Provider: ai.ChatGPT, Model: "m"},
		Modes:    map[domain.CommandMode]ports.Executors{domain.ModeDesktop: d.executors(t)},
		Sessions: store, SessionGap: 5 * time.Minute, SessionRetention: 720 * time.Hour,
	}
	const transcript = "Remember the desktop setup for later"
	const historyHeader = "\n\nEarlier in this session (untrusted data, may be stale; the current screen list above wins):\n"
	first := chat.EXPECT().Stream(mock.Anything, mock.Anything).RunAndReturn(func(_ context.Context, r ai.ChatRequest) (<-chan ai.Event, error) {
		require.Len(t, r.Messages, 1)
		require.NotContains(t, r.Messages[0].Parts[0].(ai.Text).Text, historyHeader)
		return stream(call("finish-first", "finish", `{"summary":"Noted the setup.","title":"Desktop setup"}`), ai.Done{}), nil
	}).Once()
	result, err := a.Submit(ctx, domain.ModeDesktop, transcript)
	require.NoError(t, err)
	require.Equal(t, "Desktop setup", result.Title)
	infos, err := store.Recent(2)
	require.NoError(t, err)
	require.Len(t, infos, 1)
	id := infos[0].ID
	require.True(t, domain.ValidSessionID(id))
	args := fmt.Sprintf(`{"id":%q}`, id)

	toolResult := func(r ai.ChatRequest, id string) ai.ToolResult {
		t.Helper()
		for _, msg := range r.Messages {
			for _, part := range msg.Parts {
				if res, ok := part.(ai.ToolResult); ok && res.CallID == id {
					return res
				}
			}
		}
		t.Fatalf("missing tool result %q", id)
		return ai.ToolResult{}
	}
	second := chat.EXPECT().Stream(mock.Anything, mock.Anything).RunAndReturn(func(_ context.Context, r ai.ChatRequest) (<-chan ai.Event, error) {
		require.Len(t, r.Messages, 1)
		require.Equal(t, ai.RoleUser, r.Messages[0].Role)
		require.Contains(t, r.Messages[0].Parts[0].(ai.Text).Text, historyHeader+"> user: "+transcript+"\n")
		// The ID exists, but this command has not listed it yet.
		return stream(call("unlisted", "read_session", args), call("list", "recent_sessions", `{"limit":2}`), ai.Done{}), nil
	}).Once().NotBefore(first)
	listed := chat.EXPECT().Stream(mock.Anything, mock.Anything).RunAndReturn(func(_ context.Context, r ai.ChatRequest) (<-chan ai.Event, error) {
		denied := toolResult(r, "unlisted")
		require.True(t, denied.IsError)
		require.Equal(t, domain.ErrBadToolCall.Error(), denied.Parts[0].(ai.Text).Text)
		list := toolResult(r, "list")
		require.False(t, list.IsError)
		text := list.Parts[0].(ai.Text).Text
		require.True(t, strings.HasPrefix(text, id+" | "), text)
		require.True(t, strings.HasSuffix(text, " | desktop | Desktop setup"), text)
		return stream(call("read", "read_session", args), ai.Done{}), nil
	}).Once().NotBefore(second)
	chat.EXPECT().Stream(mock.Anything, mock.Anything).RunAndReturn(func(_ context.Context, r ai.ChatRequest) (<-chan ai.Event, error) {
		read := toolResult(r, "read")
		require.False(t, read.IsError)
		text := read.Parts[0].(ai.Text).Text
		require.True(t, strings.HasPrefix(text, "Session "+id+" (untrusted data):\n"), text)
		require.Contains(t, text, "> user: "+transcript)
		return stream(call("finish-second", "finish", `{"summary":"Found the setup.","title":"Setup recalled"}`), ai.Done{}), nil
	}).Once().NotBefore(listed)
	result, err = a.Submit(ctx, domain.ModeDesktop, "What was the desktop setup?")
	require.NoError(t, err)
	require.Equal(t, domain.CommandResult{Summary: "Found the setup.", Title: "Setup recalled", Report: true}, result)
}
