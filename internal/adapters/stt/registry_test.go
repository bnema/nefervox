package stt

import (
	"bytes"
	"testing"

	"bnema.dev/libnefer/ai"
	"bnema.dev/libnefer/ai/credentials/oauth"
	anthropic "bnema.dev/libnefer/ai/stt/anthropic"
	chatgpt "bnema.dev/libnefer/ai/stt/chatgpt"
	"bnema.dev/nefervox/internal/ports"
	"bnema.dev/zerowrap"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"bnema.dev/nefervox/internal/adapters/aibridge"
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

func TestOAuthProvidersUseAIModuleThroughAibridge(t *testing.T) {
	var logs bytes.Buffer
	logger := zerowrap.New(zerowrap.Config{Format: "json", Output: &logs})
	for _, name := range []string{"anthropic", "chatgpt"} {
		store := portsmocks.NewMockCredentialStore(t)
		login, ok := Providers[name].Login(Deps{Store: store}).(*aibridge.Authenticator)
		if assert.True(t, ok, name) {
			assert.Equal(t, name, login.CLIName)
			inner, ok := login.Inner.(*oauth.Login)
			if assert.True(t, ok, name) {
				assert.Equal(t, "nefervox", inner.AppName)
				assert.Equal(t, aibridge.AIProvider(name), inner.Provider)
			}
		}
		store.EXPECT().Get(name).Return(domain.StoredCredential{OAuth: &domain.OAuthToken{AccessToken: "a"}}, nil).Once()
		transcriber, err := Providers[name].New(Deps{Store: store, Log: logger})
		require.NoError(t, err, name)
		tr, ok := transcriber.(*aibridge.StreamingTranscriber)
		require.True(t, ok, name)
		assert.Equal(t, name, tr.CLIName)
		_, isStream := transcriber.(ports.StreamTranscriber)
		assert.True(t, isStream, name)
		var src ai.CredentialSource
		switch inner := tr.Inner.(type) {
		case *anthropic.Transcriber:
			src = inner.Credentials
		case *chatgpt.Transcriber:
			src = inner.Credentials
		}
		source, ok := src.(*oauth.Source)
		if assert.True(t, ok, name) {
			assert.Equal(t, "nefervox", source.AppName)
			// The source logs into Deps.Log.
			logs.Reset()
			source.Log.Warn("probe")
			assert.Contains(t, logs.String(), `"message":"probe"`, name)
			assert.Equal(t, aibridge.AIProvider(name), source.Provider)
		}
	}
}
