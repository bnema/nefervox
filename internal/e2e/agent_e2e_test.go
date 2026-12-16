//go:build e2e && unix

package e2e

import (
	"context"
	"encoding/json"
	"image/png"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"syscall"
	"testing"
	"time"

	"bnema.dev/libnefer/ai"
	"bnema.dev/libnefer/session"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"

	"bnema.dev/nefervox/internal/adapters/headless"
	"bnema.dev/nefervox/internal/adapters/planner"
	"bnema.dev/nefervox/internal/core"
	"bnema.dev/nefervox/internal/domain"
	aimocks "bnema.dev/nefervox/internal/mocks/ai"
)

func requireTools(t *testing.T) string {
	t.Helper()
	bin, err := session.ResolveBin()
	if err == nil {
		bin, err = exec.LookPath(bin)
	}
	if err != nil {
		t.Skipf("neferwl unavailable: %v", err)
	}
	for _, name := range []string{"foot", "nvim"} {
		if _, err := exec.LookPath(name); err != nil {
			t.Skipf("%s unavailable: %v", name, err)
		}
	}
	return bin
}

func isolate(t *testing.T) {
	for _, key := range []string{"XDG_RUNTIME_DIR", "XDG_STATE_HOME", "XDG_CONFIG_HOME", "XDG_CACHE_HOME", "HOME"} {
		t.Setenv(key, t.TempDir())
	}
	t.Setenv("WAYLAND_DISPLAY", "")
}

func roots(t *testing.T) []string {
	t.Helper()
	roots, err := filepath.Glob("/tmp/nvh-*")
	require.NoError(t, err)
	return roots
}

func newRoots(t *testing.T, before []string) []string {
	t.Helper()
	after := roots(t)
	return slices.DeleteFunc(after, func(path string) bool { return slices.Contains(before, path) })
}

func setup(t *testing.T) (*core.Agent, *aimocks.MockChat, context.Context, string, string, []string) {
	t.Helper()
	bin := requireTools(t)
	isolate(t)
	before := roots(t)
	t.Cleanup(func() { require.Empty(t, newRoots(t, before), "leaked session roots") })
	chat := aimocks.NewMockChat(t)
	results := t.TempDir()
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	t.Cleanup(cancel)
	a := &core.Agent{Planner: &planner.Planner{Chat: chat, Provider: ai.ChatGPT, Model: "m"}, Workspaces: &headless.Workspaces{Opts: headless.Options{Bin: bin, ResultDir: results, Size: "1024x640", TTL: 2 * time.Minute}}}
	return a, chat, ctx, results, bin, before
}

func tool(id, name, key, value string) ai.ToolCallEvent {
	args := []byte(`{}`)
	if key != "" {
		args, _ = json.Marshal(map[string]string{key: value})
	}
	return ai.ToolCallEvent{Call: ai.ToolCall{ID: id, Name: name, Args: args}}
}

func stream(events ...ai.Event) <-chan ai.Event {
	c := make(chan ai.Event, len(events))
	for _, e := range events {
		c <- e
	}
	close(c)
	return c
}

func TestAgentEditorDemo(t *testing.T) {
	a, chat, ctx, _, _, _ := setup(t)
	const text = "Bonjour NeferVox\nligne deux"
	chat.EXPECT().Stream(mock.Anything, mock.Anything).Return(stream(tool("1", "type_text", "text", "Bonjour NeferVox\n"), tool("2", "type_text", "text", "ligne deux"), tool("3", "read_document", "", ""), ai.Done{}), nil).Once()
	chat.EXPECT().Stream(mock.Anything, mock.Anything).RunAndReturn(func(_ context.Context, r ai.ChatRequest) (<-chan ai.Event, error) {
		last := r.Messages[len(r.Messages)-1]
		require.Equal(t, ai.RoleUser, last.Role)
		for _, part := range last.Parts {
			if res, ok := part.(ai.ToolResult); ok && res.CallID == "3" {
				require.False(t, res.IsError)
				require.Contains(t, res.Parts[0].(ai.Text).Text, text)
				return stream(tool("4", "finish", "summary", "Note written"), ai.Done{}), nil
			}
		}
		t.Fatal("missing read_document result")
		return nil, nil
	}).Once()
	res, err := a.Submit(ctx, domain.ModeHeadless, "Write a note")
	require.NoError(t, err)
	require.Equal(t, "Note written", res.Summary)
	data, err := os.ReadFile(filepath.Join(res.Artifact, "document.txt"))
	require.NoError(t, err)
	require.Equal(t, text+"\n", string(data))
	f, err := os.Open(filepath.Join(res.Artifact, "screen.png"))
	require.NoError(t, err)
	defer f.Close()
	_, err = png.Decode(f)
	require.NoError(t, err)
	entries, err := filepath.Glob(filepath.Join(os.Getenv("XDG_RUNTIME_DIR"), "neferwl", "sessions", "*"))
	require.NoError(t, err)
	require.Empty(t, entries)
}

func interruptedStream(chat *aimocks.MockChat) (ready <-chan struct{}, next chan<- ai.Event) {
	acted := make(chan struct{})
	follow := make(chan ai.Event, 1)
	chat.EXPECT().Stream(mock.Anything, mock.Anything).RunAndReturn(func(ctx context.Context, _ ai.ChatRequest) (<-chan ai.Event, error) {
		out := make(chan ai.Event)
		go func() {
			defer close(out)
			send := func(e ai.Event) bool {
				select {
				case out <- e:
					return true
				case <-ctx.Done():
					return false
				}
			}
			if !send(tool("1", "type_text", "text", "a")) || !send(ai.TextDelta{Text: "after first action"}) {
				return
			}
			close(acted)
			select {
			case <-ctx.Done():
				out <- ai.Done{Err: ctx.Err()}
			case event := <-follow:
				if send(event) {
					send(ai.Done{})
				}
			}
		}()
		return out, nil
	}).Once()
	return acted, follow
}

func runInterrupted(t *testing.T, ctx context.Context, cancel context.CancelFunc, a *core.Agent) <-chan error {
	t.Helper()
	done := make(chan error, 1)
	go func() {
		defer close(done)
		_, err := a.Submit(ctx, domain.ModeHeadless, "Write a note")
		done <- err
	}()
	t.Cleanup(func() {
		cancel()
		<-done // Join Submit even if an assertion fails before reading the result.
	})
	return done
}

func awaitAction(t *testing.T, ctx context.Context, ready <-chan struct{}, done <-chan error) {
	t.Helper()
	select {
	case <-ready:
	case err := <-done:
		t.Fatalf("agent ended before first action: %v", err)
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
}

func TestAgentCancel(t *testing.T) {
	a, chat, ctx, results, _, _ := setup(t)
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	ready, _ := interruptedStream(chat)
	done := runInterrupted(t, ctx, cancel, a)
	awaitAction(t, ctx, ready, done)
	cancel()
	require.ErrorIs(t, <-done, domain.ErrCanceled)
	entries, err := os.ReadDir(results)
	require.NoError(t, err)
	require.Empty(t, entries)
}

func TestAgentSessionLost(t *testing.T) {
	a, chat, ctx, results, bin, before := setup(t)
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	ready, next := interruptedStream(chat)
	done := runInterrupted(t, ctx, cancel, a)
	awaitAction(t, ctx, ready, done)
	paths := newRoots(t, before)
	require.Len(t, paths, 1)
	root := paths[0]
	cmd := exec.CommandContext(ctx, bin, "session", "ls", "--json")
	cmd.Env = append(os.Environ(), "XDG_RUNTIME_DIR="+filepath.Join(root, "rt"))
	data, err := cmd.Output()
	require.NoError(t, err)
	var sessions []struct {
		ID  string `json:"id"`
		PID int    `json:"pid"`
	}
	require.NoError(t, json.Unmarshal(data, &sessions))
	require.Len(t, sessions, 1)
	require.Greater(t, sessions[0].PID, 1)
	require.Regexp(t, `^nvh-[0-9a-f]{8}$`, sessions[0].ID)
	require.DirExists(t, filepath.Join(root, "rt", "neferwl", "sessions", sessions[0].ID))
	require.NoError(t, syscall.Kill(sessions[0].PID, syscall.SIGKILL))
	next <- tool("2", "type_text", "text", "b")
	require.ErrorIs(t, <-done, domain.ErrSessionLost)
	entries, err := os.ReadDir(results)
	require.NoError(t, err)
	require.Empty(t, entries)
}
