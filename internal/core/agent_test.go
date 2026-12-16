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
		plannerCheck := planner.EXPECT().Check().Return(false, nil).Once()
		wsCheck := workspaces.EXPECT().Check().Return(nil).Once()
		begin := planner.EXPECT().Begin(transcript, false).Return(conv).Once()
		open := workspaces.EXPECT().Open(mock.Anything, false).RunAndReturn(func(ctx context.Context, _ bool) (ports.Workspace, error) {
			close(opening)
			select {
			case <-releaseOpen:
				return ws, nil
			case <-ctx.Done():
				return nil, ctx.Err()
			}
		}).Once()
		mock.InOrder(plannerCheck, wsCheck, begin)
		open.NotBefore(wsCheck)

		// Release Open only after the first callback has started and is blocked.
		go func() {
			<-firstAct
			synctest.Wait()
			ws.AssertNotCalled(t, "Type", mock.Anything, "Note")
			close(releaseOpen)
		}()

		obs := domain.Observation{EditorFocused: true, Windows: 1}
		typed := ws.EXPECT().Type(mock.Anything, "Note").Return(obs, nil).Once()
		key := ws.EXPECT().Key(mock.Anything, "Return").Return(obs, nil).Once()
		doc := ws.EXPECT().Document(mock.Anything).Return("Note\n", nil).Once()
		keep := ws.EXPECT().Keep(mock.Anything).Return(artifact, nil).Once()
		closed := ws.EXPECT().Close().Return(nil).Once()
		var pending []domain.ToolResult
		turn1 := conv.EXPECT().Turn(mock.Anything, mock.Anything).RunAndReturn(func(_ context.Context, act func(domain.ToolCall) domain.ToolResult) (int, error) {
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
		turn2 := conv.EXPECT().Turn(mock.Anything, mock.Anything).RunAndReturn(func(_ context.Context, act func(domain.ToolCall) domain.ToolResult) (int, error) {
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
		mock.InOrder(begin, turn1, typed, key, doc, turn2, keep, closed)

		res, err := a.Submit(context.Background(), domain.ModeHeadless, transcript)
		require.NoError(t, err)
		require.Equal(t, domain.CommandResult{Summary: "Note written", Artifact: artifact}, res)
	})
}
