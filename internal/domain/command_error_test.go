package domain_test

import (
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
