package anthropicoauth

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"testing"
	"time"

	"bnema.dev/nefervox/internal/adapters/credentials/oauth"
	"bnema.dev/nefervox/internal/domain"
	portsmocks "bnema.dev/nefervox/internal/mocks/ports"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"
)

func TestProviderAndAuthorizeURL(t *testing.T) {
	assert.Equal(t, "https://platform.claude.com/v1/oauth/token", Provider.TokenURL)
	link := (oauth.Client{Provider: Provider}).AuthorizeURL("http://localhost:53692/callback", "challenge", "verifier")
	expected := url.Values{"response_type": {"code"}, "client_id": {clientID}, "redirect_uri": {"http://localhost:53692/callback"}, "scope": {"org:create_api_key user:profile user:inference"}, "code_challenge": {"challenge"}, "code_challenge_method": {"S256"}, "state": {"verifier"}, "code": {"true"}}
	assert.Equal(t, "https://claude.ai/oauth/authorize?"+expected.Encode(), link)
}

func TestLoginAndRefreshWire(t *testing.T) {
	var state, redirect string
	calls := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		assert.Equal(t, "application/json", r.Header.Get("Content-Type"))
		assert.Equal(t, "application/json", r.Header.Get("Accept"))
		fields := map[string]string{}
		if !assert.NoError(t, json.NewDecoder(r.Body).Decode(&fields)) {
			return
		}
		if calls == 0 {
			assert.Equal(t, map[string]string{"grant_type": "authorization_code", "client_id": clientID, "code": "code#unchanged", "redirect_uri": redirect, "code_verifier": state, "state": state}, fields)
			_, _ = io.WriteString(w, `{"access_token":"access","refresh_token":"refresh","expires_in":3600}`)
		} else {
			assert.Equal(t, map[string]string{"grant_type": "refresh_token", "client_id": clientID, "refresh_token": "refresh"}, fields)
			_, _ = io.WriteString(w, `{"access_token":"new","refresh_token":"rotated","expires_in":3600}`)
		}
		calls++
	}))
	defer srv.Close()
	store := portsmocks.NewMockCredentialStore(t)
	store.EXPECT().Put("anthropic", mock.MatchedBy(func(c domain.StoredCredential) bool {
		return c.OAuth != nil && c.OAuth.AccessToken == "access" && c.OAuth.AccountID == "" && !c.OAuth.Expiry.IsZero()
	})).Return(nil).Once()
	login := &oauth.Login{Store: store, Provider: "anthropic", Client: oauth.Client{Provider: Provider, TokenURL: srv.URL}, Addr: "127.0.0.1:0", Out: io.Discard, Timeout: 5 * time.Second}
	login.OpenBrowser = func(link string) error {
		u, err := url.Parse(link)
		require.NoError(t, err)
		q := u.Query()
		state = q.Get("state")
		redirect = q.Get("redirect_uri")
		require.NotEmpty(t, state)
		sum := sha256.Sum256([]byte(state))
		assert.Equal(t, base64.RawURLEncoding.EncodeToString(sum[:]), q.Get("code_challenge"))
		assert.Equal(t, "S256", q.Get("code_challenge_method"))
		assert.Equal(t, "true", q.Get("code"))
		assert.Equal(t, "org:create_api_key user:profile user:inference", q.Get("scope"))
		assert.Contains(t, redirect, "http://localhost:")
		assert.Contains(t, redirect, "/callback")
		go func() {
			resp, err := http.Get(redirect + "?" + url.Values{"code": {"code#unchanged"}, "state": {state}}.Encode())
			if assert.NoError(t, err) {
				_ = resp.Body.Close() // response unused; only the callback matters
			}
		}()
		return nil
	}
	require.NoError(t, login.Login(context.Background()))
	old := domain.OAuthToken{AccessToken: "access", RefreshToken: "refresh", Expiry: time.Now().Add(-time.Hour)}
	store.EXPECT().Get("anthropic").Return(domain.StoredCredential{OAuth: &old}, nil).Once()
	store.EXPECT().Put("anthropic", mock.MatchedBy(func(c domain.StoredCredential) bool {
		return c.OAuth.AccessToken == "new" && c.OAuth.RefreshToken == "rotated" && c.OAuth.AccountID == ""
	})).Return(nil).Once()
	credential, err := (&oauth.Source{Store: store, Provider: "anthropic", Client: oauth.Client{Provider: Provider, TokenURL: srv.URL}}).Credential(context.Background())
	require.NoError(t, err)
	assert.Equal(t, domain.Credential{AccessToken: "new"}, credential)
	assert.Equal(t, 2, calls)
}

func TestSourceRequiresOwnLogin(t *testing.T) {
	store := portsmocks.NewMockCredentialStore(t)
	store.EXPECT().Get("anthropic").Return(domain.StoredCredential{}, domain.ErrNotLoggedIn).Twice()
	src := &oauth.Source{Store: store, Provider: "anthropic", Client: oauth.Client{Provider: Provider}}
	assert.ErrorIs(t, src.LoggedIn(), domain.ErrNotLoggedIn)
	_, err := src.Credential(context.Background())
	assert.ErrorIs(t, err, domain.ErrNotLoggedIn)
	assert.ErrorContains(t, err, "nefervox login anthropic")
}
