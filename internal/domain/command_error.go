package domain

import (
	"errors"
	"fmt"
)

// ErrorClass identifies an error without formatting its potentially sensitive message.
func ErrorClass(err error) string {
	if err == nil {
		return ""
	}
	return fmt.Sprintf("%T", err)
}

// KnownErrorClass returns a stable, message-free name for a known domain error.
// Matches in joined errors use this order, with specific stop reasons before
// the generic action_failed wrapper. Unknown errors have no class.
func KnownErrorClass(err error) string {
	for _, known := range [...]struct {
		err   error
		class string
	}{
		{ErrUserTakeover, "user_takeover"},
		{ErrDesktopLocked, "desktop_locked"},
		{ErrFocusChanged, "focus_changed"},
		{ErrKeyboardTargetUnverified, "keyboard_target_unverified"},
		{ErrStaleTarget, "stale_target"},
		{ErrDeclined, "declined"},
		{ErrSessionLost, "session_lost"},
		{ErrActionUncertain, "action_uncertain"},
		{ErrUnexpectedState, "unexpected_state"},
		{ErrAgentLimit, "agent_limit"},
		{ErrAgentStopped, "agent_stopped"},
		{ErrModelTransient, "model_transient"},
		{ErrDesktopUnavailable, "desktop_unavailable"},
		{ErrCapabilityMissing, "capability_missing"},
		{ErrCommandUnavailable, "command_unavailable"},
		{ErrUnauthorized, "unauthorized"},
		{ErrBadToolCall, "bad_tool_call"},
		{ErrNoSpeech, "no_speech"},
		{ErrCanceled, "canceled"},
		{ErrActionFailed, "action_failed"},
	} {
		if errors.Is(err, known.err) {
			return known.class
		}
	}
	return ""
}

type commandLoginError struct {
	error
	provider string
}

func (e *commandLoginError) Unwrap() error { return e.error }

// WithCommandLoginProvider associates an authorization failure with a known
// provider without using the failure's message as a source of display text.
func WithCommandLoginProvider(err error, provider string) error {
	var existing *commandLoginError
	if !errors.Is(err, ErrUnauthorized) || errors.As(err, &existing) {
		return err
	}
	switch provider {
	case "chatgpt", "anthropic", "openai":
		return &commandLoginError{error: err, provider: provider}
	default:
		return err
	}
}

// CommandErrorMessage presents known command failures without exposing provider
// or workspace error messages, including messages inside joined errors.
func CommandErrorMessage(err error) string {
	if errors.Is(err, ErrCommandUnavailable) {
		return "Desktop commands are not available yet"
	}
	if errors.Is(err, ErrUnauthorized) {
		var login *commandLoginError
		if errors.As(err, &login) {
			return "Provider login required: run nefervox login " + login.provider
		}
		return "Provider login required: run nefervox login <provider>"
	}
	for _, known := range []error{ErrNoSpeech, ErrCapabilityMissing, ErrSessionLost, ErrActionFailed, ErrActionUncertain, ErrUnexpectedState, ErrAgentLimit, ErrAgentStopped, ErrModelTransient, ErrDesktopUnavailable, ErrUserTakeover, ErrDesktopLocked, ErrStaleTarget, ErrFocusChanged, ErrDeclined} {
		if errors.Is(err, known) {
			return known.Error()
		}
	}
	return "Command failed"
}
