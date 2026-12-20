package headless

import (
	"context"
	"fmt"

	"bnema.dev/nefervox/internal/domain"
	"bnema.dev/nefervox/internal/ports"
)

// Executors adapts isolated editor workspaces to the agent executor ports.
type Executors struct{ Opts Options }

var (
	_ ports.Executors = Executors{}
	_ ports.Executor  = executor{}
)

func (e Executors) Tools() domain.ToolSet { return domain.EditorTools() }

func (e Executors) Check() error { return checkWorkspace(e.Opts) }

func (e Executors) Open(ctx context.Context, vision bool) (ports.Executor, error) {
	ws, err := openWorkspace(ctx, e.Opts, vision)
	if err != nil {
		return nil, err
	}
	return executor{ws: ws}, nil
}

type executor struct{ ws *workspace }

func (executor) Brief() string {
	return "Workspace: an empty text document is open in an editor, cursor at the start, in insert mode."
}

// Vision is true: the editor screenshot needs no extra rights.
func (executor) Vision() bool { return true }

func (executor) Prompt(domain.Action) string { return "" }
func (executor) Lost() <-chan struct{}       { return nil }
func (executor) LossErr() error              { return nil }
func (executor) Pause()                      {}
func (executor) Resume()                     {}

func (e executor) Keep(ctx context.Context) (string, error) { return e.ws.Keep(ctx) }
func (e executor) Close() error                             { return e.ws.Close() }

func (e executor) Run(ctx context.Context, a domain.Action) (domain.ToolResult, error) {
	var obs domain.Observation
	var err error
	switch a.Tool {
	case domain.ToolReadDocument:
		text, err := e.ws.Document(ctx)
		return domain.ToolResult{Text: text}, err
	case domain.ToolLook:
		image, err := e.ws.Look(ctx)
		return domain.ToolResult{Text: "screenshot attached", Image: image, ImageRole: domain.ImageLook}, err
	case domain.ToolTypeText:
		obs, err = e.ws.Type(ctx, a.Text)
	case domain.ToolPressKey:
		obs, err = e.ws.Key(ctx, a.Key)
	default:
		return domain.ToolResult{}, fmt.Errorf("%w: unsupported editor tool", domain.ErrActionFailed)
	}
	if err != nil {
		return domain.ToolResult{}, err
	}
	if !obs.EditorFocused {
		return domain.ToolResult{}, domain.ErrUnexpectedState
	}
	return domain.ToolResult{Text: fmt.Sprintf("ok: editor focused, %d window(s)", obs.Windows)}, nil
}

func (executor) Authorize(domain.Action) (string, bool) { return "", false }
func (executor) Granted(domain.Action)                  {}
