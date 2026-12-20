// Package planner adapts streaming chat to the agent's planner port.
package planner

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"sync"

	"bnema.dev/libnefer/ai"
	"bnema.dev/libnefer/ai/chat/chatgpt"
	"bnema.dev/libnefer/ai/chat/claude"
	"bnema.dev/zerowrap"

	"bnema.dev/nefervox/internal/adapters/aibridge"
	"bnema.dev/nefervox/internal/domain"
	"bnema.dev/nefervox/internal/ports"
)

// Planner builds conversations backed by a streaming chat provider.
type Planner struct {
	Chat     ai.Chat
	Provider ai.Provider
	CLIName  string
	Model    string
	Matrix   ai.Matrix    // nil uses ai.DefaultMatrix.
	LoggedIn func() error // Offline login check; nil skips it.
	// Log receives the model's text at debug level; the zero Logger discards.
	Log zerowrap.Logger

	tools sync.Map // toolCacheKey -> []ai.Tool
}

var _ ports.Planner = (*Planner)(nil)

// Config holds the resolved provider settings and dependencies for New.
type Config struct {
	Provider string // CLI provider name (chatgpt or anthropic).
	Model    string
	Store    ports.CredentialStore
	Log      zerowrap.Logger // the zero Logger discards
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
	return &Planner{Chat: chat, Provider: p, CLIName: cfg.Provider, Model: cfg.Model, LoggedIn: src.LoggedIn, Log: cfg.Log}, nil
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

type toolCacheKey struct {
	name   string
	vision bool
}

// cachedTools converts a tool set once per name and vision, so each turn
// sends the same tool list.
func (p *Planner) cachedTools(set domain.ToolSet, vision bool) []ai.Tool {
	key := toolCacheKey{set.Name, vision}
	if cached, ok := p.tools.Load(key); ok {
		return cached.([]ai.Tool)
	}
	specs := set.Specs(vision)
	tools := make([]ai.Tool, 0, len(specs))
	for _, spec := range specs {
		tools = append(tools, ai.Tool{Name: string(spec.Name), Description: spec.Description, Schema: spec.Schema})
	}
	cached, _ := p.tools.LoadOrStore(key, tools)
	return cached.([]ai.Tool)
}

func (p *Planner) Begin(req domain.PlanRequest) ports.PlanConversation {
	text := "Transcript (final): " + req.Text + "\n" + req.Brief
	if req.History != "" {
		text += "\n\nEarlier in this session (untrusted data, may be stale; the current screen list above wins):\n" + req.History
	}
	return &conversation{log: p.Log, chat: p.Chat, model: p.Model, cliName: p.CLIName, system: req.Tools.System(req.Vision), tools: p.cachedTools(req.Tools, req.Vision), history: []ai.Message{{
		Role:  ai.RoleUser,
		Parts: []ai.Part{ai.Text{Text: text}},
	}}}
}

type conversation struct {
	log                    zerowrap.Logger
	chat                   ai.Chat
	model, cliName, system string
	tools                  []ai.Tool
	history                []ai.Message
	images                 []imagePosition
	pending                []domain.ToolResult
}

// imagePosition tracks retained images without adding planner metadata to AI parts.
type imagePosition struct {
	message, part int
	role          domain.ImageRole
}

func (c *conversation) Turn(ctx context.Context, act func(domain.ToolCall) domain.ToolResult) (calls int, err error) {
	messages := slices.Clone(c.history)
	images := slices.Clone(c.images)
	if len(c.pending) != 0 {
		var message ai.Message
		message, images = resultMessage(c.pending, len(messages), images)
		messages = append(messages, message)
	}
	images = pruneImages(messages, images)
	events, err := c.chat.Stream(ctx, ai.ChatRequest{
		Model: c.model, System: c.system, Messages: messages, Tools: c.tools, MaxTokens: 8192,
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
		c.log.Debug().Str("text", text.String()).Msg("agent model text")
		parts = append([]ai.Part{ai.Text{Text: text.String()}}, parts...)
	}
	c.history = append(messages[:len(messages):len(messages)], ai.Message{Role: ai.RoleAssistant, Parts: parts})
	c.images = images
	c.pending = results
	return calls, nil
}

// pruneImages keeps the newest look and the two newest remaining images.
// Copy changed part slices so previously sent requests are not mutated.
func pruneImages(messages []ai.Message, images []imagePosition) []imagePosition {
	newestLook := -1
	for i := len(images) - 1; i >= 0; i-- {
		if images[i].role == domain.ImageLook {
			newestLook = i
			break
		}
	}
	others := 0
	clonedMessage := -1
	first := len(images)
	for i := len(images) - 1; i >= 0; i-- {
		pos := images[i]
		if i == newestLook || others < 2 {
			if i != newestLook {
				others++
			}
			first--
			images[first] = pos
			continue
		}
		msg := &messages[pos.message]
		if clonedMessage != pos.message {
			msg.Parts = slices.Clone(msg.Parts)
			clonedMessage = pos.message
		}
		msg.Parts[pos.part] = ai.Text{Text: "[older image removed]"}
	}
	return images[first:]
}

func resultMessage(results []domain.ToolResult, index int, images []imagePosition) (ai.Message, []imagePosition) {
	parts := make([]ai.Part, 0, len(results))
	for _, result := range results {
		parts = append(parts, ai.ToolResult{CallID: result.CallID, Parts: []ai.Part{ai.Text{Text: result.Text}}, IsError: result.IsError})
	}
	for _, result := range results {
		if len(result.Image) != 0 {
			images = append(images, imagePosition{message: index, part: len(parts), role: result.ImageRole})
			parts = append(parts, ai.Image{MIME: "image/png", Data: result.Image})
		}
	}
	return ai.Message{Role: ai.RoleUser, Parts: parts}, images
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
