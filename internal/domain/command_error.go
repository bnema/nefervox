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

// CommandErrorMessage presents known command failures without exposing provider
// or workspace error messages, including messages inside joined errors.
func CommandErrorMessage(err error) string {
	if errors.Is(err, ErrCommandUnavailable) {
		return "Desktop commands are not available yet"
	}
	if errors.Is(err, ErrUnauthorized) {
		return "Provider login required: run nefervox login <provider>"
	}
	for _, known := range []error{ErrNoSpeech, ErrCapabilityMissing, ErrSessionLost, ErrActionFailed, ErrActionUncertain, ErrUnexpectedState, ErrAgentLimit, ErrAgentStopped, ErrModelTransient} {
		if errors.Is(err, known) {
			return known.Error()
		}
	}
	return "Command failed"
}
