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
