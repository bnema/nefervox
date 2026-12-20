package planner

import (
	"bytes"
	"context"
	"testing"

	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"

	"bnema.dev/libnefer/ai"
	"bnema.dev/nefervox/internal/domain"
	aimocks "bnema.dev/nefervox/internal/mocks/ai"
	"bnema.dev/zerowrap"
)

func eventStream(events ...ai.Event) <-chan ai.Event {
	ch := make(chan ai.Event, len(events))
	for _, event := range events {
		ch <- event
	}
	close(ch)
	return ch
}

func TestCheckAndBeginAreOffline(t *testing.T) {
	p := Planner{Chat: aimocks.NewMockChat(t), Provider: ai.ChatGPT, CLIName: "chatgpt"}
	p.Matrix = ai.Matrix{ai.ChatGPT: {ai.Tools: ai.No}}
	_, err := p.Check()
	require.ErrorIs(t, err, domain.ErrCapabilityMissing)
	p.Matrix = ai.Matrix{ai.ChatGPT: {ai.Tools: ai.Yes, ai.Images: ai.No}}
	vision, err := p.Check()
	require.NoError(t, err)
	require.False(t, vision)
	require.NotNil(t, p.Begin(domain.PlanRequest{Text: "note", Vision: vision, Tools: domain.EditorTools()}))
	p.LoggedIn = func() error { return ai.ErrLoginExpired }
	_, err = p.Check()
	require.ErrorIs(t, err, domain.ErrUnauthorized)
}

func TestConversationToolsAndRetry(t *testing.T) {
	for _, tc := range []struct {
		name   string
		vision bool
		count  int
	}{{"text", false, 4}, {"vision", true, 5}} {
		t.Run(tc.name, func(t *testing.T) {
			chat := aimocks.NewMockChat(t)
			var logs bytes.Buffer
			p := Planner{Chat: chat, Model: "model", CLIName: "chatgpt", Log: zerowrap.New(zerowrap.Config{Level: "debug", Format: "json", Output: &logs})}
			set := domain.EditorTools()
			conv := p.Begin(domain.PlanRequest{Text: "write a note", Brief: "Workspace: test brief.", Vision: tc.vision, Tools: set})
			ctx := context.Background()
			initial := ai.Message{Role: ai.RoleUser, Parts: []ai.Part{ai.Text{Text: "Transcript (final): write a note\nWorkspace: test brief."}}}
			first := ai.ToolCall{ID: "1", Name: "read_document", Args: []byte(`{}`)}
			second := ai.ToolCall{ID: "2", Name: "press_key", Args: []byte(`{"key":"Return"}`)}
			if tc.vision {
				first = ai.ToolCall{ID: "1", Name: "look", Args: []byte(`{}`)}
			}
			var request ai.ChatRequest
			chat.EXPECT().Stream(ctx, mock.Anything).RunAndReturn(func(_ context.Context, req ai.ChatRequest) (<-chan ai.Event, error) {
				require.Equal(t, "model", req.Model)
				require.Equal(t, set.System(tc.vision), req.System)
				require.Equal(t, 8192, req.MaxTokens)
				require.Equal(t, []ai.Message{initial}, req.Messages)
				require.Len(t, req.Tools, tc.count)
				for i, spec := range domain.Tools(tc.vision) {
					require.Equal(t, ai.Tool{Name: string(spec.Name), Description: spec.Description, Schema: spec.Schema}, req.Tools[i])
				}
				request = req
				return eventStream(ai.TextDelta{Text: "Checking "}, ai.ToolCallEvent{Call: first}, ai.TextDelta{Text: "now"}, ai.ToolCallEvent{Call: second}, ai.Done{}), nil
			}).Once()
			var got []domain.ToolCall
			var image []byte
			if tc.vision {
				image = []byte("png")
			}
			calls, err := conv.Turn(ctx, func(call domain.ToolCall) domain.ToolResult {
				got = append(got, call)
				if call.ID == "1" {
					return domain.ToolResult{CallID: call.ID, Text: "first result", Image: image}
				}
				return domain.ToolResult{CallID: call.ID, Text: "refused", IsError: true}
			})
			require.NoError(t, err)
			require.Equal(t, 2, calls)
			require.Equal(t, []domain.ToolCall{{ID: first.ID, Name: first.Name, Args: first.Args}, {ID: second.ID, Name: second.Name, Args: second.Args}}, got)
			require.Contains(t, logs.String(), `{"level":"debug","text":"Checking now",`)

			parts := []ai.Part{
				ai.ToolResult{CallID: "1", Parts: []ai.Part{ai.Text{Text: "first result"}}},
				ai.ToolResult{CallID: "2", Parts: []ai.Part{ai.Text{Text: "refused"}}, IsError: true},
			}
			if tc.vision {
				parts = append(parts, ai.Image{MIME: "image/png", Data: image})
			}
			request.Messages = []ai.Message{initial,
				{Role: ai.RoleAssistant, Parts: []ai.Part{ai.Text{Text: "Checking now"}, first, second}},
				{Role: ai.RoleUser, Parts: parts},
			}
			chat.EXPECT().Stream(ctx, request).Return(nil, &ai.HTTPError{Status: 429}).Once()
			calls, err = conv.Turn(ctx, nil)
			require.ErrorIs(t, err, domain.ErrModelTransient)
			require.Zero(t, calls)

			chat.EXPECT().Stream(ctx, request).Return(eventStream(ai.Done{}), nil).Once()
			calls, err = conv.Turn(ctx, nil)
			require.NoError(t, err)
			require.Zero(t, calls)
		})
	}
}

func TestConversationErrors(t *testing.T) {
	chat := aimocks.NewMockChat(t)
	p := Planner{Chat: chat, CLIName: "chatgpt"}
	ctx := context.Background()
	chat.EXPECT().Stream(ctx, mock.Anything).Return(nil, ai.ErrLoginExpired).Once()
	calls, err := p.Begin(domain.PlanRequest{Text: "note", Tools: domain.EditorTools()}).Turn(ctx, nil)
	require.ErrorIs(t, err, domain.ErrUnauthorized)
	require.Zero(t, calls)

	call := ai.ToolCall{ID: "1", Name: "read_document", Args: []byte(`{}`)}
	chat.EXPECT().Stream(ctx, mock.Anything).Return(eventStream(ai.ToolCallEvent{Call: call}, ai.Done{Err: ai.ErrIncomplete}), nil).Once()
	calls, err = p.Begin(domain.PlanRequest{Text: "note", Tools: domain.EditorTools()}).Turn(ctx, func(c domain.ToolCall) domain.ToolResult {
		require.Equal(t, domain.ToolCall{ID: call.ID, Name: call.Name, Args: call.Args}, c)
		return domain.ToolResult{CallID: c.ID}
	})
	require.ErrorIs(t, err, domain.ErrModelTransient)
	require.Equal(t, 1, calls)
}

func TestBeginCachesSpecsByToolSetAndVision(t *testing.T) {
	p := &Planner{}
	for _, set := range []domain.ToolSet{domain.EditorTools(), domain.DesktopTools()} {
		specs := set.Specs
		calls := 0
		set.Specs = func(vision bool) []domain.ToolSpec {
			calls++
			return specs(vision)
		}
		for _, vision := range []bool{false, true} {
			req := domain.PlanRequest{Text: "request", Brief: "brief", Vision: vision, Tools: set}
			first := p.Begin(req).(*conversation)
			req.Tools.System = func(vision bool) string { return set.System(vision) + " changed" }
			second := p.Begin(req).(*conversation)
			require.Equal(t, set.System(vision), first.system)
			require.Equal(t, set.System(vision)+" changed", second.system)
			require.Same(t, &first.tools[0], &second.tools[0])
			require.Len(t, first.tools, len(specs(vision)))
			for i, spec := range specs(vision) {
				require.Equal(t, string(spec.Name), first.tools[i].Name)
			}
		}
		require.Equal(t, 2, calls)
	}
	// Each planner has its own cache.
	other := (&Planner{}).Begin(domain.PlanRequest{Tools: domain.EditorTools()}).(*conversation)
	first := p.Begin(domain.PlanRequest{Tools: domain.EditorTools()}).(*conversation)
	require.NotSame(t, &first.tools[0], &other.tools[0])
}

func TestDesktopPromptSentToModel(t *testing.T) {
	chat := aimocks.NewMockChat(t)
	p := Planner{Chat: chat, Model: "model"}
	tools := domain.DesktopTools()
	conv := p.Begin(domain.PlanRequest{Text: "compare options", Vision: true, Tools: tools})
	ctx := t.Context()
	chat.EXPECT().Stream(ctx, mock.Anything).RunAndReturn(func(_ context.Context, req ai.ChatRequest) (<-chan ai.Event, error) {
		require.Equal(t, tools.System(true), req.System)
		require.Contains(t, req.System, "Keep going on your own until the goal is reached or you are truly blocked;")
		require.Contains(t, req.System, "Call finish exactly once with a report")
		return eventStream(ai.Done{}), nil
	}).Once()
	_, err := conv.Turn(ctx, func(domain.ToolCall) domain.ToolResult {
		t.Fatal("unexpected tool call")
		return domain.ToolResult{}
	})
	require.NoError(t, err)
}

func TestConversationPrunesImages(t *testing.T) {
	chat := aimocks.NewMockChat(t)
	p := Planner{Chat: chat, Model: "model"}
	c := p.Begin(domain.PlanRequest{Text: "inspect the screen", Vision: true, Tools: domain.DesktopTools()}).(*conversation)
	ctx := t.Context()
	var events []ai.Event
	for _, id := range []string{"look1", "look2", "look3", "look4", "look5", "look6", "zoom1", "zoom2", "zoom3"} {
		name := "look"
		if id[0] == 'z' {
			name = "zoom"
		}
		events = append(events, ai.ToolCallEvent{Call: ai.ToolCall{ID: id, Name: name}})
	}
	chat.EXPECT().Stream(ctx, mock.Anything).Return(eventStream(append(events, ai.Done{})...), nil).Once()
	calls, err := c.Turn(ctx, func(call domain.ToolCall) domain.ToolResult {
		role := domain.ImageLook
		if call.Name == "zoom" {
			role = domain.ImageZoom
		}
		return domain.ToolResult{CallID: call.ID, Text: call.ID, Image: []byte(call.ID), ImageRole: role}
	})
	require.NoError(t, err)
	require.Equal(t, 9, calls)

	check := func(messages []ai.Message) {
		var images []string
		var placeholders, results int
		for _, msg := range messages {
			for _, part := range msg.Parts {
				switch part := part.(type) {
				case ai.Image:
					images = append(images, string(part.Data))
				case ai.Text:
					if part.Text == "[older image removed]" {
						placeholders++
					}
				case ai.ToolResult:
					require.Equal(t, []ai.Part{ai.Text{Text: part.CallID}}, part.Parts)
					results++
				}
			}
		}
		require.Equal(t, []string{"look6", "zoom2", "zoom3"}, images)
		require.Equal(t, 6, placeholders)
		require.Equal(t, 9, results)
	}
	for range 2 {
		chat.EXPECT().Stream(ctx, mock.Anything).RunAndReturn(func(_ context.Context, req ai.ChatRequest) (<-chan ai.Event, error) {
			require.Equal(t, 8192, req.MaxTokens)
			check(req.Messages)
			return eventStream(ai.Done{}), nil
		}).Once()
		_, err := c.Turn(ctx, nil)
		require.NoError(t, err)
		check(c.history)
		require.Empty(t, c.pending)
	}
}

func TestConversationFirstMessageHistory(t *testing.T) {
	const initial = "Transcript (final): continue\nCurrent windows: editor"
	for _, tc := range []struct{ name, history, want string }{
		{"empty", "", initial},
		{"with history", "> user: write a note\n= note written", initial + "\n\nEarlier in this session (untrusted data, may be stale; the current screen list above wins):\n> user: write a note\n= note written"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := t.Context()
			chat := aimocks.NewMockChat(t)
			chat.EXPECT().Stream(ctx, mock.Anything).RunAndReturn(func(_ context.Context, req ai.ChatRequest) (<-chan ai.Event, error) {
				require.Equal(t, []ai.Message{{Role: ai.RoleUser, Parts: []ai.Part{ai.Text{Text: tc.want}}}}, req.Messages)
				return eventStream(ai.Done{}), nil
			}).Once()
			p := Planner{Chat: chat}
			conv := p.Begin(domain.PlanRequest{Text: "continue", Brief: "Current windows: editor", History: tc.history, Tools: domain.DesktopTools()})
			_, err := conv.Turn(ctx, nil)
			require.NoError(t, err)
		})
	}
}
