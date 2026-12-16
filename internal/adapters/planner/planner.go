// Package planner adapts streaming chat to the headless agent's planner port.
package planner

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"slices"
	"strings"
	"sync"

	"bnema.dev/libnefer/ai"
	"bnema.dev/libnefer/ai/chat/chatgpt"
	"bnema.dev/libnefer/ai/chat/claude"

	"bnema.dev/nefervox/internal/adapters/aibridge"
	"bnema.dev/nefervox/internal/domain"
	"bnema.dev/nefervox/internal/ports"
)

const systemPrompt = "You operate an isolated text editor for the user, through tools only. The request comes from speech and may contain recognition errors. The editor shows one document in insert mode. Edit it with type_text and press_key, batching several calls in one reply. Call read_document to check the result before you finish; call look only if text is not enough. Never ask questions. Call finish exactly once with a one-sentence summary in the user's language. If the request cannot be done in this editor, call finish and say why."

// Planner builds conversations backed by a streaming chat provider.
type Planner struct {
	Chat     ai.Chat
	Provider ai.Provider
	CLIName  string
	Model    string
	Matrix   ai.Matrix    // nil uses ai.DefaultMatrix.
	LoggedIn func() error // Offline login check; nil skips it.
}

var _ ports.Planner = (*Planner)(nil)

// Config holds the resolved provider settings and dependencies for New.
type Config struct {
	Provider string // CLI provider name (chatgpt or anthropic).
	Model    string
	Store    ports.CredentialStore
	Log      *slog.Logger
}

// New builds a planner without contacting the provider.
func New(cfg Config) (*Planner, error) {
	p := aibridge.AIProvider(cfg.Provider)
	src, err := aibridge.NewSource(&aibridge.AIStore{Inner: cfg.Store}, p, cfg.Log)
	if err != nil {
		return nil, err
	}
	var chat ai.Chat
	switch p {
	case ai.ChatGPT:
		chat = chatgpt.New(chatgpt.Options{Creds: src})
	case ai.Claude:
		chat = claude.New(claude.Options{Creds: src})
	}
	return &Planner{Chat: chat, Provider: p, CLIName: cfg.Provider, Model: cfg.Model, LoggedIn: src.LoggedIn}, nil
}

func (p *Planner) Check() (vision bool, err error) {
	matrix := p.Matrix
	if matrix == nil {
		matrix = ai.DefaultMatrix
	}
	if err := matrix.Require(p.Provider, ai.Tools); err != nil {
		return false, fmt.Errorf("%w: %w", domain.ErrCapabilityMissing, err)
	}
	if p.LoggedIn != nil {
		if err := p.LoggedIn(); err != nil {
			return false, aibridge.MapErrorFor(err, p.CLIName)
		}
	}
	return matrix.Support(p.Provider, ai.Images) != ai.No, nil
}

var (
	textTools   = sync.OnceValue(func() []ai.Tool { return convertTools(false) })
	visionTools = sync.OnceValue(func() []ai.Tool { return convertTools(true) })
)

func convertTools(vision bool) []ai.Tool {
	specs := domain.Tools(vision)
	tools := make([]ai.Tool, 0, len(specs))
	for _, spec := range specs {
		tools = append(tools, ai.Tool{Name: string(spec.Name), Description: spec.Description, Schema: spec.Schema})
	}
	return tools
}

func (p *Planner) Begin(text string, vision bool) ports.PlanConversation {
	toolList := textTools
	if vision {
		toolList = visionTools
	}
	return &conversation{chat: p.Chat, model: p.Model, cliName: p.CLIName, tools: toolList(), history: []ai.Message{{
		Role:  ai.RoleUser,
		Parts: []ai.Part{ai.Text{Text: "Transcript (final): " + text + "\nWorkspace: an empty text document is open in an editor, cursor at the start, in insert mode."}},
	}}}
}

type conversation struct {
	chat           ai.Chat
	model, cliName string
	tools          []ai.Tool
	history        []ai.Message
	pending        []domain.ToolResult
}

func (c *conversation) Turn(ctx context.Context, act func(domain.ToolCall) domain.ToolResult) (calls int, err error) {
	messages := slices.Clone(c.history)
	if len(c.pending) != 0 {
		messages = append(messages, resultMessage(c.pending))
	}
	events, err := c.chat.Stream(ctx, ai.ChatRequest{
		Model: c.model, System: systemPrompt, Messages: messages, Tools: c.tools, MaxTokens: 2048,
	})
	if err != nil {
		return 0, mapError(err, c.cliName)
	}
	var text strings.Builder
	var parts []ai.Part
	var results []domain.ToolResult
	for event := range events {
		switch e := event.(type) {
		case ai.TextDelta:
			text.WriteString(e.Text)
		case ai.ToolCallEvent:
			parts = append(parts, e.Call)
			results = append(results, act(domain.ToolCall{ID: e.Call.ID, Name: e.Call.Name, Args: e.Call.Args}))
			calls++
		case ai.Done:
			err = e.Err
		}
	}
	if err != nil {
		return calls, mapError(err, c.cliName)
	}
	if text.Len() != 0 {
		parts = append([]ai.Part{ai.Text{Text: text.String()}}, parts...)
	}
	c.history = append(messages[:len(messages):len(messages)], ai.Message{Role: ai.RoleAssistant, Parts: parts})
	c.pending = results
	return calls, nil
}

func resultMessage(results []domain.ToolResult) ai.Message {
	parts := make([]ai.Part, 0, len(results))
	for _, result := range results {
		parts = append(parts, ai.ToolResult{CallID: result.CallID, Parts: []ai.Part{ai.Text{Text: result.Text}}, IsError: result.IsError})
	}
	for _, result := range results {
		if len(result.Image) != 0 {
			parts = append(parts, ai.Image{MIME: "image/png", Data: result.Image})
		}
	}
	return ai.Message{Role: ai.RoleUser, Parts: parts}
}

func mapError(err error, cliName string) error {
	var httpErr *ai.HTTPError
	var streamErr *ai.StreamError
	if errors.As(err, &httpErr) && (httpErr.Status == http.StatusTooManyRequests || httpErr.Status >= 500) ||
		errors.Is(err, ai.ErrIncomplete) || errors.As(err, &streamErr) {
		return fmt.Errorf("%w: %w", domain.ErrModelTransient, err)
	}
	return aibridge.MapErrorFor(err, cliName)
}
