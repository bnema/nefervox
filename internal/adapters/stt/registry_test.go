package stt

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"bnema.dev/nefervox/internal/adapters/config"
	"bnema.dev/nefervox/internal/adapters/credentials/anthropicoauth"
	"bnema.dev/nefervox/internal/adapters/credentials/chatgptoauth"
	"bnema.dev/nefervox/internal/adapters/credentials/oauth"
	"bnema.dev/nefervox/internal/adapters/stt/anthropic"
	"bnema.dev/nefervox/internal/adapters/stt/chatgpt"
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
	assert.ErrorContains(t, err, "anthropic, chatgpt, openai")
}

func TestChatGPTRequiresOwnLogin(t *testing.T) {
	for _, credential := range []domain.StoredCredential{{}, {APIKey: "not-oauth"}} {
		store := portsmocks.NewMockCredentialStore(t)
		store.EXPECT().Get("chatgpt").Return(credential, nil).Once()
		transcriber, err := Providers["chatgpt"].New(Deps{Store: store})
		assert.Nil(t, transcriber)
		assert.ErrorIs(t, err, domain.ErrNotLoggedIn)
		assert.ErrorContains(t, err, "nefervox login chatgpt")
	}
	store := portsmocks.NewMockCredentialStore(t)
	store.EXPECT().Get("chatgpt").Return(domain.StoredCredential{}, domain.ErrNotLoggedIn).Once()
	transcriber, err := Providers["chatgpt"].New(Deps{Store: store})
	assert.Nil(t, transcriber)
	assert.ErrorIs(t, err, domain.ErrNotLoggedIn)
	assert.ErrorContains(t, err, "nefervox login chatgpt")
}

func TestChatGPTStoredLoginIsCheckedOffline(t *testing.T) {
	store := portsmocks.NewMockCredentialStore(t)
	store.EXPECT().Get("chatgpt").Return(domain.StoredCredential{OAuth: &domain.OAuthToken{AccessToken: "token"}}, nil).Once()
	transcriber, err := Providers["chatgpt"].New(Deps{Store: store})
	require.NoError(t, err)
	assert.NotNil(t, transcriber)
}

func TestAnthropicLoginCheckedOffline(t *testing.T) {
	for _, c := range []domain.StoredCredential{{}, {APIKey: "wrong"}, {OAuth: &domain.OAuthToken{AccessToken: "token"}}} {
		store := portsmocks.NewMockCredentialStore(t)
		store.EXPECT().Get("anthropic").Return(c, nil).Once()
		tr, err := Providers["anthropic"].New(Deps{Store: store})
		if c.OAuth != nil {
			require.NoError(t, err)
			assert.NotNil(t, tr)
		} else {
			assert.Nil(t, tr)
			assert.ErrorIs(t, err, domain.ErrNotLoggedIn)
			assert.ErrorContains(t, err, "nefervox login anthropic")
		}
	}
}

func TestOAuthProvidersUseGenericLoginAndSource(t *testing.T) {
	providers := map[string]oauth.Provider{"anthropic": anthropicoauth.Provider, "chatgpt": chatgptoauth.Provider}
	for name, provider := range providers {
		store := portsmocks.NewMockCredentialStore(t)
		login, ok := Providers[name].Login(Deps{Store: store}).(*oauth.Login)
		if assert.True(t, ok, name) {
			assert.Equal(t, name, login.Provider)
			assert.Equal(t, provider.ClientID, login.Client.Provider.ClientID)
			assert.Same(t, store, login.Store)
		}
		store.EXPECT().Get(name).Return(domain.StoredCredential{OAuth: &domain.OAuthToken{AccessToken: "a"}}, nil).Once()
		transcriber, err := Providers[name].New(Deps{Store: store})
		require.NoError(t, err, name)
		var src any
		switch tr := transcriber.(type) {
		case *anthropic.Transcriber:
			src = tr.Credentials
		case *chatgpt.Transcriber:
			src = tr.Credentials
		}
		source, ok := src.(*oauth.Source)
		if assert.True(t, ok, name) {
			assert.Equal(t, name, source.Provider)
			assert.Equal(t, provider.ClientID, source.Client.Provider.ClientID)
		}
	}
}
