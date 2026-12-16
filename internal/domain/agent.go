package domain

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"slices"
	"time"
	"unicode"
	"unicode/utf8"
)

type ToolName string

const (
	ToolTypeText     ToolName = "type_text"
	ToolPressKey     ToolName = "press_key"
	ToolReadDocument ToolName = "read_document"
	ToolLook         ToolName = "look"
	ToolFinish       ToolName = "finish"
)

// AllowedKeys is the press_key enum, in schema order.
var AllowedKeys = [...]string{"Return", "Tab", "BackSpace", "Delete", "Up", "Down", "Left", "Right", "Home", "End", "Ctrl+Left", "Ctrl+Right"}

type ToolSpec struct {
	Name        ToolName
	Description string
	Schema      []byte // JSON Schema
}

const emptyToolSchema = `{"type":"object","properties":{},"additionalProperties":false}`

var agentTools = func() [5]ToolSpec {
	keys, err := json.Marshal(AllowedKeys)
	if err != nil {
		panic(err) // An array of strings is always JSON-encodable.
	}
	return [5]ToolSpec{
		{ToolTypeText, "Type text into the document.", []byte(`{"type":"object","properties":{"text":{"type":"string","minLength":1,"maxLength":4096,"description":"Text typed at the cursor; \\n starts a new line."}},"required":["text"],"additionalProperties":false}`)},
		{ToolPressKey, "Press one editing key.", []byte(`{"type":"object","properties":{"key":{"type":"string","enum":` + string(keys) + `}},"required":["key"],"additionalProperties":false}`)},
		{ToolReadDocument, "Save the document and return its full text.", []byte(emptyToolSchema)},
		{ToolLook, "Return a screenshot of the editor. Use only when text is not enough.", []byte(emptyToolSchema)},
		{ToolFinish, "End the task with a one-sentence summary for the user.", []byte(`{"type":"object","properties":{"summary":{"type":"string","minLength":1,"maxLength":280}},"required":["summary"],"additionalProperties":false}`)},
	}
}()

var textAgentTools = [...]ToolSpec{agentTools[0], agentTools[1], agentTools[2], agentTools[4]}

// Tools returns the shared, read-only tool list, without look when vision is false.
func Tools(vision bool) []ToolSpec {
	if vision {
		return agentTools[:]
	}
	return textAgentTools[:]
}

type ToolCall struct {
	ID, Name string
	Args     []byte
}

type Action struct {
	Tool               ToolName
	Text, Key, Summary string
}

// ParseAction validates one complete tool call before it can become an action.
func ParseAction(c ToolCall) (Action, error) {
	a := Action{Tool: ToolName(c.Name)}
	var field string
	var dst *string
	switch a.Tool {
	case ToolTypeText:
		field, dst = "text", &a.Text
	case ToolPressKey:
		field, dst = "key", &a.Key
	case ToolFinish:
		field, dst = "summary", &a.Summary
	case ToolReadDocument, ToolLook:
		if len(bytes.TrimSpace(c.Args)) == 0 {
			return a, nil
		}
	default:
		return Action{}, ErrBadToolCall
	}

	// Check the exact property spelling and count. Struct decoding alone
	// accepts case-insensitive matches and duplicate keys.
	d := json.NewDecoder(bytes.NewReader(c.Args))
	d.DisallowUnknownFields()
	if tok, err := d.Token(); err != nil || tok != json.Delim('{') {
		return Action{}, ErrBadToolCall
	}
	if dst != nil {
		if tok, err := d.Token(); err != nil || tok != field || d.Decode(dst) != nil {
			return Action{}, ErrBadToolCall
		}
	}
	if tok, err := d.Token(); err != nil || tok != json.Delim('}') {
		return Action{}, ErrBadToolCall
	}
	if _, err := d.Token(); err != io.EOF {
		return Action{}, ErrBadToolCall
	}

	switch a.Tool {
	case ToolTypeText:
		if !validActionText(a.Text, 4096, true) {
			return Action{}, ErrBadToolCall
		}
	case ToolPressKey:
		if !slices.Contains(AllowedKeys[:], a.Key) {
			return Action{}, ErrBadToolCall
		}
	case ToolFinish:
		if !validActionText(a.Summary, 280, false) {
			return Action{}, ErrBadToolCall
		}
	}
	return a, nil
}

func validActionText(s string, maxRunes int, multiline bool) bool {
	if s == "" || utf8.RuneCountInString(s) > maxRunes {
		return false
	}
	for _, r := range s {
		if unicode.IsControl(r) && !(multiline && (r == '\n' || r == '\t')) {
			return false
		}
	}
	return true
}

type ToolResult struct {
	CallID, Text string
	Image        []byte
	IsError      bool
}

type Observation struct {
	EditorFocused bool
	Windows       int
}

type CommandResult struct{ Summary, Artifact string }

type AgentLimits struct {
	MaxTurns, MaxActions, MaxShots, MaxToolErrors, ModelRetries int
	RetryDelay, Timeout                                         time.Duration
}

var DefaultAgentLimits = AgentLimits{MaxTurns: 8, MaxActions: 64, MaxShots: 4, MaxToolErrors: 3, ModelRetries: 1, RetryDelay: time.Second, Timeout: 2 * time.Minute}

var (
	ErrBadToolCall       = errors.New("invalid tool call")
	ErrCapabilityMissing = errors.New("missing capability")
	ErrSessionLost       = errors.New("headless session lost")
	ErrActionFailed      = errors.New("action refused")
	ErrActionUncertain   = errors.New("action timed out and may have run")
	ErrUnexpectedState   = errors.New("the editor lost focus")
	ErrAgentLimit        = errors.New("command took too many steps")
	ErrAgentStopped      = errors.New("the model stopped without finishing")
	ErrModelTransient    = errors.New("model temporarily unavailable")
)
