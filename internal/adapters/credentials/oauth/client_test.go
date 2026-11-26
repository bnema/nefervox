package oauth

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"sync/atomic"
	"testing"

	"bnema.dev/nefervox/internal/domain"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestTokenEncodingAndState(t *testing.T) {
	for _, jsonBody := range []bool{false, true} {
		for _, sendState := range []bool{false, true} {
			t.Run(fmt.Sprintf("json=%t/state=%t", jsonBody, sendState), func(t *testing.T) {
				calls := 0
				srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					fields := map[string]string{}
					if jsonBody {
						assert.Equal(t, "application/json", r.Header.Get("Content-Type"))
						if !assert.NoError(t, json.NewDecoder(r.Body).Decode(&fields)) {
							return
						}
					} else {
						assert.Equal(t, "application/x-www-form-urlencoded", r.Header.Get("Content-Type"))
						if !assert.NoError(t, r.ParseForm()) {
							return
						}
						for k := range r.PostForm {
							fields[k] = r.PostForm.Get(k)
						}
					}
					expected := map[string]string{"client_id": "client"}
					if calls == 0 {
						expected["grant_type"] = "authorization_code"
						expected["code"] = "code"
						expected["code_verifier"] = "verifier"
						expected["redirect_uri"] = "http://localhost/cb"
						if sendState {
							expected["state"] = "actual-state"
						}
					} else {
						expected["grant_type"] = "refresh_token"
						expected["refresh_token"] = "refresh"
					}
					assert.Equal(t, expected, fields)
					calls++
					_, _ = io.WriteString(w, `{"access_token":"access"}`)
				}))
				defer srv.Close()
				c := Client{Provider: Provider{TokenURL: srv.URL, ClientID: "client", JSONBody: jsonBody, StateInTokenRequest: sendState}}
				_, err := c.Exchange(context.Background(), "code", "verifier", "http://localhost/cb", "actual-state")
				require.NoError(t, err)
				tok, err := c.Refresh(context.Background(), domain.OAuthToken{RefreshToken: "refresh", IDToken: "id", AccountID: "account"})
				require.NoError(t, err)
				assert.Equal(t, "refresh", tok.RefreshToken)
				assert.Equal(t, "id", tok.IDToken)
				assert.Equal(t, "account", tok.AccountID)
				assert.Equal(t, 2, calls)
			})
		}
	}
}

func TestLoginState(t *testing.T) {
	verifier, challenge, err := pkce()
	require.NoError(t, err)
	assert.NotEqual(t, verifier, challenge)
	state, err := loginState(Provider{StateIsVerifier: true}, verifier)
	require.NoError(t, err)
	assert.Equal(t, verifier, state)
	state, err = loginState(Provider{}, verifier)
	require.NoError(t, err)
	assert.NotEqual(t, verifier, state)
	assert.NotEmpty(t, state)
}

func TestAuthorizeConfiguration(t *testing.T) {
	c := Client{Provider: Provider{AuthURL: "https://provider/authorize", ClientID: "client", Scopes: "scope", ExtraAuthorizeArgs: map[string]string{"extra": "value"}}}
	u, err := url.Parse(c.AuthorizeURL("redirect", "challenge", "state"))
	require.NoError(t, err)
	assert.Equal(t, url.Values{"response_type": {"code"}, "client_id": {"client"}, "scope": {"scope"}, "redirect_uri": {"redirect"}, "code_challenge": {"challenge"}, "code_challenge_method": {"S256"}, "state": {"state"}, "extra": {"value"}}, u.Query())
}

func TestTokenRequestRejectsRedirectAndHidesBody(t *testing.T) {
	var forwarded atomic.Int32
	other := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		forwarded.Add(1)
		_, _ = io.WriteString(w, `{"access_token":"access"}`)
	}))
	defer other.Close()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/redirect" {
			http.Redirect(w, r, other.URL, http.StatusTemporaryRedirect)
			return
		}
		w.WriteHeader(http.StatusBadRequest)
		_, _ = io.WriteString(w, `{"error":"invalid_grant","detail":"secret-marker"}`)
	}))
	defer srv.Close()

	_, err := Client{Provider: Provider{TokenURL: srv.URL + "/redirect"}}.Refresh(context.Background(), domain.OAuthToken{RefreshToken: "refresh"})
	require.EqualError(t, err, "token request: HTTP 307")
	assert.Zero(t, forwarded.Load(), "the refresh token must not follow a redirect")

	_, err = Client{Provider: Provider{TokenURL: srv.URL}}.Refresh(context.Background(), domain.OAuthToken{RefreshToken: "refresh"})
	require.EqualError(t, err, "token request: HTTP 400")
	assert.NotContains(t, err.Error(), "secret-marker")
}
