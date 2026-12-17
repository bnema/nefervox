package aibridge

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"bnema.dev/libnefer/ai"
	"bnema.dev/zerowrap"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"

	"bnema.dev/nefervox/internal/domain"
	aimocks "bnema.dev/nefervox/internal/mocks/ai"
	portsmocks "bnema.dev/nefervox/internal/mocks/ports"
)

func TestMapError(t *testing.T) {
	boom := errors.New("boom")
	tests := []struct {
		name         string
		in           error
		unauthorized bool
		notLoggedIn  bool
	}{
		{"nil", nil, false, false},
		{"not logged in", ai.ErrNotLoggedIn, true, true},
		{"wrapped not logged in", fmt.Errorf("run: %w", ai.ErrNotLoggedIn), true, true},
		{"login expired", ai.ErrLoginExpired, true, false},
		{"http 401", &ai.HTTPError{Status: 401}, true, false},
		{"http 403 wrapped", fmt.Errorf("send: %w", &ai.HTTPError{Status: 403, Code: "forbidden"}), true, false},
		{"http 500", &ai.HTTPError{Status: 500}, false, false},
		{"http 302", &ai.HTTPError{Status: 302}, false, false},
		{"unsupported", &ai.UnsupportedError{Provider: ai.Claude, Capability: ai.Tools}, false, false},
		{"incomplete", ai.ErrIncomplete, false, false},
		{"stream error", &ai.StreamError{Code: "overloaded"}, false, false},
		{"canceled", context.Canceled, false, false},
		{"other", boom, false, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := MapError(tt.in)
			if tt.in == nil {
				assert.NoError(t, got)
				return
			}
			assert.Equal(t, tt.unauthorized, errors.Is(got, domain.ErrUnauthorized))
			assert.Equal(t, tt.notLoggedIn, errors.Is(got, domain.ErrNotLoggedIn))
			assert.ErrorIs(t, got, tt.in, "the ai cause stays matchable")
			assert.Equal(t, tt.in.Error(), got.Error())
		})
	}
}

func TestMapErrorKeepsDomainError(t *testing.T) {
	err := fmt.Errorf("x: %w", domain.ErrNotLoggedIn)
	assert.Same(t, err, MapError(err))
}

func TestMapErrorTypedStillReachable(t *testing.T) {
	got := MapError(fmt.Errorf("w: %w", &ai.HTTPError{Status: 401, Code: "c"}))
	var he *ai.HTTPError
	require.ErrorAs(t, got, &he)
	assert.Equal(t, "c", he.Code)
}

func TestAuthenticator(t *testing.T) {
	inner := aimocks.NewMockAuthenticator(t)
	inner.EXPECT().Login(mock.Anything).Return(nil).Once()
	require.NoError(t, (&Authenticator{Inner: inner}).Login(context.Background()))
	inner.EXPECT().Login(mock.Anything).Return(ai.ErrLoginExpired).Once()
	assert.ErrorIs(t, (&Authenticator{Inner: inner}).Login(context.Background()), domain.ErrUnauthorized)
}

func TestCredentialStoreMapping(t *testing.T) {
	inner := aimocks.NewMockCredentialStore(t)
	s := &CredentialStore{Inner: inner}
	exp := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	dc := domain.StoredCredential{APIKey: "k", OAuth: &domain.OAuthToken{AccessToken: "a", RefreshToken: "r", Expiry: exp, IDToken: "i", AccountID: "id"}}
	ac := ai.StoredCredential{APIKey: "k", OAuth: &ai.OAuthToken{AccessToken: "a", RefreshToken: "r", Expiry: exp, IDToken: "i", AccountID: "id"}}

	inner.EXPECT().Put(ai.Claude, ac).Return(nil).Once()
	require.NoError(t, s.Put("anthropic", dc))
	inner.EXPECT().Put(ai.ChatGPT, ac).Return(nil).Once()
	require.NoError(t, s.Put("chatgpt", dc))
	inner.EXPECT().Get(ai.Claude).Return(ac, nil).Once()
	got, err := s.Get("anthropic")
	require.NoError(t, err)
	assert.Equal(t, dc, got)
	inner.EXPECT().Delete(ai.Provider("openai")).Return(nil).Once()
	require.NoError(t, s.Delete("openai"))

	inner.EXPECT().Get(ai.ChatGPT).Return(ai.StoredCredential{}, ai.ErrNotLoggedIn).Once()
	_, err = s.Get("chatgpt")
	assert.ErrorIs(t, err, domain.ErrNotLoggedIn)

	inner.EXPECT().Put(ai.Claude, ai.StoredCredential{APIKey: "x"}).Return(errors.New("disk")).Once()
	assert.EqualError(t, s.Put("anthropic", domain.StoredCredential{APIKey: "x"}), "disk")
}

func TestNewSourceAndLogin(t *testing.T) {
	store := aimocks.NewMockCredentialStore(t)
	for _, p := range []ai.Provider{ai.Claude, ai.ChatGPT} {
		var logs bytes.Buffer
		src, err := NewSource(store, p, zerowrap.New(zerowrap.Config{Format: "json", Output: &logs}))
		require.NoError(t, err)
		// The source's slog records reach the zerowrap logger.
		src.Log.Warn("token refresh failed", "provider", string(p))
		assert.Contains(t, logs.String(), `"level":"warn"`)
		assert.Contains(t, logs.String(), `"provider":"`+string(p)+`"`)
		assert.Contains(t, logs.String(), `"message":"token refresh failed"`)
		assert.Equal(t, "nefervox", src.AppName)
		assert.Equal(t, p, src.Provider)
		login, err := NewLogin(store, p, nil, io.Discard)
		require.NoError(t, err)
		assert.Equal(t, "nefervox", login.AppName)
		assert.Equal(t, p, login.Provider)
	}
	_, err := NewSource(store, "openai", zerowrap.Logger{})
	assert.ErrorIs(t, err, ErrUnknownProvider)
	_, err = NewLogin(store, "openai", nil, io.Discard)
	assert.ErrorIs(t, err, ErrUnknownProvider)
}

func TestDefaultPath(t *testing.T) {
	t.Setenv("XDG_STATE_HOME", "rel/state")
	assert.Equal(t, filepath.Join("rel/state", "nefervox", "auth.json"), DefaultPath())
	t.Setenv("XDG_STATE_HOME", "")
	t.Setenv("HOME", "/h")
	assert.Equal(t, "/h/.local/state/nefervox/auth.json", DefaultPath())
}

// The fixture was written by the nefervox filestore before the switch.
func TestExistingAuthFileReadAndRoundTrip(t *testing.T) {
	orig, err := os.ReadFile("testdata/auth.json")
	require.NoError(t, err)
	path := filepath.Join(t.TempDir(), "auth.json")
	require.NoError(t, os.WriteFile(path, orig, 0o600))
	s := &CredentialStore{Inner: NewFileStore(path)}

	claude, err := s.Get("anthropic")
	require.NoError(t, err)
	assert.Equal(t, "fixture-claude-access", claude.OAuth.AccessToken)
	assert.Equal(t, "fixture-claude-refresh", claude.OAuth.RefreshToken)
	gpt, err := s.Get("chatgpt")
	require.NoError(t, err)
	assert.Equal(t, "fixture-account", gpt.OAuth.AccountID)
	assert.Equal(t, "fixture-id-token", gpt.OAuth.IDToken)
	key, err := s.Get("openai")
	require.NoError(t, err)
	assert.Equal(t, "sk-fixture-key", key.APIKey)

	// Rewriting every entry leaves the file byte-identical.
	require.NoError(t, s.Put("anthropic", claude))
	require.NoError(t, s.Put("chatgpt", gpt))
	require.NoError(t, s.Put("openai", key))
	after, err := os.ReadFile(path)
	require.NoError(t, err)
	assert.Equal(t, string(orig), string(after))

	// The Claude entry lives under "anthropic" and stays there.
	require.NoError(t, s.Delete("anthropic"))
	_, err = s.Get("anthropic")
	assert.ErrorIs(t, err, domain.ErrNotLoggedIn)
	require.NoError(t, s.Put("anthropic", claude))
	after, err = os.ReadFile(path)
	require.NoError(t, err)
	assert.Equal(t, string(orig), string(after))
}

func TestLoginHintUsesCLIName(t *testing.T) {
	for _, tt := range []struct{ cli, want string }{
		{"anthropic", "unauthorized: not logged in: run nefervox login anthropic"},
		{"chatgpt", "unauthorized: not logged in: run nefervox login chatgpt"},
	} {
		// What oauth.Source returns for ai.Claude is "run nefervox login claude".
		err := MapErrorFor(fmt.Errorf("%w: run nefervox login claude", ai.ErrNotLoggedIn), tt.cli)
		assert.EqualError(t, err, tt.want)
		assert.ErrorIs(t, err, domain.ErrNotLoggedIn)
		assert.ErrorIs(t, err, domain.ErrUnauthorized)
		assert.ErrorIs(t, err, ai.ErrNotLoggedIn)
	}
}

func TestExpiredHintUsesCLIName(t *testing.T) {
	err := MapErrorFor(fmt.Errorf("%w: no refresh token, run nefervox login claude", ai.ErrLoginExpired), "anthropic")
	assert.EqualError(t, err, "unauthorized: login expired: run nefervox login anthropic")
	assert.ErrorIs(t, err, domain.ErrUnauthorized)
	assert.ErrorIs(t, err, ai.ErrLoginExpired)
	assert.NotErrorIs(t, err, domain.ErrNotLoggedIn)
}

// bothPorts only joins two mockery mocks into the one value the provider
// adapters are (Transcribe and Stream); it has no behavior of its own.
type bothPorts struct {
	*aimocks.MockTranscriber
	*aimocks.MockStreamTranscriber
}

func TestStreamingTranscriberConvertsAudio(t *testing.T) {
	inner := &bothPorts{MockTranscriber: aimocks.NewMockTranscriber(t), MockStreamTranscriber: aimocks.NewMockStreamTranscriber(t)}
	in := domain.Audio{Data: []byte{1, 2, 3}, Filename: "a.wav", MIMEType: "audio/wav", Duration: 3 * time.Second}
	inner.MockTranscriber.EXPECT().Transcribe(mock.Anything, ai.Audio{Data: []byte{1, 2, 3}, Filename: "a.wav", MIMEType: "audio/wav", Duration: 3 * time.Second}, "fr").Return("bonjour", nil).Once()
	text, err := (&StreamingTranscriber{Inner: inner}).Transcribe(context.Background(), in, "fr")
	require.NoError(t, err)
	assert.Equal(t, "bonjour", text)

	pcm := strings.NewReader("pcm")
	var got []string
	inner.MockStreamTranscriber.EXPECT().Stream(mock.Anything, pcm, "en", mock.Anything).RunAndReturn(
		func(_ context.Context, _ io.Reader, _ string, update func(string)) (string, error) {
			update("hel")
			update("hello")
			return "hello", nil
		}).Once()
	text, err = (&StreamingTranscriber{Inner: inner}).Stream(context.Background(), pcm, "en", func(s string) { got = append(got, s) })
	require.NoError(t, err)
	assert.Equal(t, "hello", text)
	assert.Equal(t, []string{"hel", "hello"}, got)
}

func TestStreamingTranscriberMapsHTTP401(t *testing.T) {
	inner := &bothPorts{MockTranscriber: aimocks.NewMockTranscriber(t), MockStreamTranscriber: aimocks.NewMockStreamTranscriber(t)}
	inner.MockStreamTranscriber.EXPECT().Stream(mock.Anything, mock.Anything, "", mock.Anything).Return("", &ai.HTTPError{Status: 401}).Once()
	_, err := (&StreamingTranscriber{Inner: inner}).Stream(context.Background(), strings.NewReader(""), "", nil)
	assert.ErrorIs(t, err, domain.ErrUnauthorized)
}

func TestStreamingTranscriberMapsBothPorts(t *testing.T) {
	inner := &bothPorts{
		MockTranscriber:       aimocks.NewMockTranscriber(t),
		MockStreamTranscriber: aimocks.NewMockStreamTranscriber(t),
	}
	inner.MockTranscriber.EXPECT().Transcribe(mock.Anything, mock.Anything, "").Return("", ai.ErrLoginExpired).Once()
	inner.MockStreamTranscriber.EXPECT().Stream(mock.Anything, mock.Anything, "", mock.Anything).Return("", ai.ErrNotLoggedIn).Once()
	tr := &StreamingTranscriber{Inner: inner, CLIName: "anthropic"}
	_, err := tr.Transcribe(context.Background(), domain.Audio{}, "")
	assert.ErrorContains(t, err, "run nefervox login anthropic")
	_, err = tr.Stream(context.Background(), strings.NewReader(""), "", nil)
	assert.ErrorIs(t, err, domain.ErrNotLoggedIn)
}

func TestAIStore(t *testing.T) {
	inner := portsmocks.NewMockCredentialStore(t)
	s := &AIStore{Inner: inner}
	inner.EXPECT().Get("anthropic").Return(domain.StoredCredential{}, domain.ErrNotLoggedIn).Once()
	_, err := s.Get(ai.Claude)
	assert.ErrorIs(t, err, ai.ErrNotLoggedIn)
	inner.EXPECT().Get("chatgpt").Return(domain.StoredCredential{OAuth: &domain.OAuthToken{AccessToken: "a"}}, nil).Once()
	c, err := s.Get(ai.ChatGPT)
	require.NoError(t, err)
	assert.Equal(t, "a", c.OAuth.AccessToken)
	inner.EXPECT().Put("anthropic", domain.StoredCredential{APIKey: "k"}).Return(nil).Once()
	require.NoError(t, s.Put(ai.Claude, ai.StoredCredential{APIKey: "k"}))
	inner.EXPECT().Delete("chatgpt").Return(nil).Once()
	require.NoError(t, s.Delete(ai.ChatGPT))
}
