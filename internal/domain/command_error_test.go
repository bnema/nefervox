package domain_test

import (
	"errors"
	"fmt"
	"testing"

	"github.com/stretchr/testify/require"

	"bnema.dev/nefervox/internal/domain"
)

func TestCommandErrorMessageOpenAILogin(t *testing.T) {
	cause := fmt.Errorf("%w: SECRET-MARKER-42", domain.ErrNotLoggedIn)
	err := domain.WithCommandLoginProvider(cause, "openai")
	require.ErrorIs(t, err, cause)
	require.Equal(t, "Provider login required: run nefervox login openai", domain.CommandErrorMessage(err))
}

func TestKnownErrorClass(t *testing.T) {
	for _, tt := range []struct {
		name string
		err  error
		want string
	}{
		{"nil", nil, ""},
		{"unknown", errors.New(domain.ErrFocusChanged.Error()), ""},
		{"focus", domain.ErrFocusChanged, "focus_changed"},
		{"unverified keyboard", domain.ErrKeyboardTargetUnverified, "keyboard_target_unverified"},
		{"wrapped", fmt.Errorf("private: %w", domain.ErrUserTakeover), "user_takeover"},
		{"joined", errors.Join(errors.New("private"), fmt.Errorf("wrapped: %w", domain.ErrDeclined)), "declined"},
		{"specific before generic", errors.Join(domain.ErrActionFailed, domain.ErrStaleTarget), "stale_target"},
	} {
		t.Run(tt.name, func(t *testing.T) { require.Equal(t, tt.want, domain.KnownErrorClass(tt.err)) })
	}
}
