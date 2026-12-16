package core

import (
	"context"
	"testing"
	"testing/synctest"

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
