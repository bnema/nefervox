package chatgptoauth

import (
	"context"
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

func idToken(account string) string {
	claims, _ := json.Marshal(map[string]any{"https://api.openai.com/auth": map[string]string{"chatgpt_account_id": account}})
	return "h." + base64.RawURLEncoding.EncodeToString(claims) + ".s"
}

// tokenServer answers like auth.openai.com and records the last form.
func tokenServer(t *testing.T, form *url.Values, body string, status int) *httptest.Server {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !assert.NoError(t, r.ParseForm()) {
			return
		}
		*form = r.PostForm
		w.WriteHeader(status)
		_, _ = io.WriteString(w, body)
	}))
	t.Cleanup(srv.Close)
	return srv
}

// browser follows the authorize URL like the user would and answers with
// a code. With forge, a request with a forged state comes first.
func browser(t *testing.T, forge bool) func(string) error {
	return func(link string) error {
		u, err := url.Parse(link)
		require.NoError(t, err)
		q := u.Query()
		assert.Equal(t, clientID, q.Get("client_id"))
		assert.Equal(t, "S256", q.Get("code_challenge_method"))
		callback := func(state string) int {
			resp, err := http.Get(q.Get("redirect_uri") + "?code=the-code&state=" + url.QueryEscape(state))
			if !assert.NoError(t, err) {
				return 0
			}
			resp.Body.Close()
			return resp.StatusCode
		}
		go func() {
			if forge {
				assert.Equal(t, http.StatusBadRequest, callback("forged"))
			}
			callback(q.Get("state"))
		}()
		return nil
	}
}

func TestLoginStoresToken(t *testing.T) {
	var form url.Values
	srv := tokenServer(t, &form, `{"access_token":"a","refresh_token":"r","expires_in":3600,"id_token":"`+idToken("acc")+`"}`, 200)
	store := portsmocks.NewMockCredentialStore(t)
	store.EXPECT().Put("chatgpt", mock.MatchedBy(func(c domain.StoredCredential) bool {
		return c.OAuth.AccessToken == "a" && c.OAuth.RefreshToken == "r" && c.OAuth.AccountID == "acc" && !c.OAuth.Expiry.IsZero()
	})).Return(nil)

	l := &oauth.Login{Store: store, Provider: "chatgpt", Client: oauth.Client{Provider: Provider, TokenURL: srv.URL}, Addr: "127.0.0.1:0",
		OpenBrowser: browser(t, false), Out: io.Discard, Timeout: 5 * time.Second}
	require.NoError(t, l.Login(context.Background()))
	assert.Equal(t, "authorization_code", form.Get("grant_type"))
	assert.Equal(t, "the-code", form.Get("code"))
	assert.NotEmpty(t, form.Get("code_verifier"))
	assert.Contains(t, form.Get("redirect_uri"), "http://localhost:")
}

func TestLoginIgnoresForgedState(t *testing.T) {
	var form url.Values
	srv := tokenServer(t, &form, `{"access_token":"a","expires_in":3600}`, 200)
	store := portsmocks.NewMockCredentialStore(t)
	store.EXPECT().Put("chatgpt", mock.Anything).Return(nil)
	l := &oauth.Login{Store: store, Provider: "chatgpt", Client: oauth.Client{Provider: Provider, TokenURL: srv.URL}, Addr: "127.0.0.1:0",
		OpenBrowser: browser(t, true), Out: io.Discard, Timeout: 5 * time.Second}
	require.NoError(t, l.Login(context.Background()))
	assert.Equal(t, "the-code", form.Get("code"))
}

func TestWireCompatibility(t *testing.T) {
	c := oauth.Client{Provider: Provider}
	expected := url.Values{
		"response_type": {"code"}, "client_id": {clientID}, "redirect_uri": {"http://localhost:1455/auth/callback"},
		"scope": {"openid profile email offline_access"}, "code_challenge": {"challenge"}, "code_challenge_method": {"S256"}, "state": {"state"},
		"id_token_add_organizations": {"true"}, "codex_cli_simplified_flow": {"true"}, "originator": {"zot"},
	}
	assert.Equal(t, "https://auth.openai.com/oauth/authorize?"+expected.Encode(), c.AuthorizeURL("http://localhost:1455/auth/callback", "challenge", "state"))
	assert.Equal(t, "https://auth.openai.com/oauth/token", Provider.TokenURL)
	calls := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(r.Body)
		if !assert.NoError(t, err) {
			return
		}
		assert.Equal(t, "application/x-www-form-urlencoded", r.Header.Get("Content-Type"))
		fields := url.Values{"client_id": {clientID}}
		if calls == 0 {
			fields.Set("grant_type", "authorization_code")
			fields.Set("code", "code")
			fields.Set("code_verifier", "verifier")
			fields.Set("redirect_uri", "http://localhost:1455/auth/callback")
		} else {
			fields.Set("grant_type", "refresh_token")
			fields.Set("refresh_token", "refresh")
		}
		assert.Equal(t, fields.Encode(), string(body))
		calls++
		_, _ = io.WriteString(w, `{"access_token":"a"}`)
	}))
	defer srv.Close()
	c.TokenURL = srv.URL
	_, err := c.Exchange(context.Background(), "code", "verifier", "http://localhost:1455/auth/callback", "state")
	require.NoError(t, err)
	_, err = c.Refresh(context.Background(), domain.OAuthToken{RefreshToken: "refresh"})
	require.NoError(t, err)
	assert.Equal(t, 2, calls)
}
