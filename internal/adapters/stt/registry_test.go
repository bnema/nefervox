package stt

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"bnema.dev/nefervox/internal/adapters/config"
	"bnema.dev/nefervox/internal/domain"
	portsmocks "bnema.dev/nefervox/internal/mocks/ports"
)

func TestEveryProviderHasTranscriberAndLogin(t *testing.T) {
	for _, n := range Names() {
		p := Providers[n]
		assert.NotNil(t, p.New, n)
		assert.NotNil(t, p.Login, n)
		assert.NotEmpty(t, p.LoginKind, n)
	}
}

func TestOpenAIKeyFromStoreThenEnv(t *testing.T) {
	cfg := &config.Config{}
	store := portsmocks.NewMockCredentialStore(t)
	t.Setenv("OPENAI_API_KEY", "")
	store.EXPECT().Get("openai").Return(domain.StoredCredential{APIKey: "stored"}, nil).Once()
	k, err := apiKey(Deps{Config: cfg, Store: store}, "openai")
	require.NoError(t, err)
	assert.Equal(t, "stored", k)

	t.Setenv("OPENAI_API_KEY", "env")
	k, err = apiKey(Deps{Config: cfg, Store: store}, "openai")
	require.NoError(t, err)
	assert.Equal(t, "env", k)
}

func TestOpenAIWithoutKey(t *testing.T) {
	t.Setenv("OPENAI_API_KEY", "")
	store := portsmocks.NewMockCredentialStore(t)
	store.EXPECT().Get("openai").Return(domain.StoredCredential{}, domain.ErrNotLoggedIn)
	_, err := apiKey(Deps{Config: &config.Config{}, Store: store}, "openai")
	assert.ErrorContains(t, err, "nefervox login openai")
}

func TestUnknownProvider(t *testing.T) {
	_, err := Lookup("nope")
	assert.ErrorContains(t, err, "chatgpt, openai")
}
