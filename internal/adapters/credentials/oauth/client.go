// Package oauth implements configurable PKCE login and token refresh.
package oauth

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"bnema.dev/nefervox/internal/domain"
)

// Provider describes an OAuth authorization-code flow.
type Provider struct {
	AuthURL, TokenURL, ClientID, Scopes            string
	RedirectHost, RedirectPort, RedirectPath       string
	ExtraAuthorizeArgs                             map[string]string
	JSONBody, StateIsVerifier, StateInTokenRequest bool
	// DisplayName labels the browser prompt; ListenerHint explains bind failures.
	DisplayName, ListenerHint string
	// ProcessToken applies provider-specific claims after decoding a response.
	ProcessToken func(*domain.OAuthToken)
}

// Client talks to the configured OAuth server.
type Client struct {
	Provider          Provider
	AuthURL, TokenURL string
	HTTP              *http.Client
	Now               func() time.Time
}

func (c Client) now() time.Time {
	if c.Now != nil {
		return c.Now()
	}
	return time.Now()
}

// AuthorizeURL is the browser URL that starts the login.
func (c Client) AuthorizeURL(redirect, challenge, state string) string {
	base := c.AuthURL
	if base == "" {
		base = c.Provider.AuthURL
	}
	q := url.Values{
		"response_type":         {"code"},
		"client_id":             {c.Provider.ClientID},
		"redirect_uri":          {redirect},
		"scope":                 {c.Provider.Scopes},
		"code_challenge":        {challenge},
		"code_challenge_method": {"S256"},
		"state":                 {state},
	}
	for k, v := range c.Provider.ExtraAuthorizeArgs {
		q.Set(k, v)
	}
	return base + "?" + q.Encode()
}

// maxTokenResponse bounds the token JSON read from the server.
const maxTokenResponse = 1 << 20

// Exchange swaps an authorization code for a token. state is sent with it
// when StateInTokenRequest is enabled.
func (c Client) Exchange(ctx context.Context, code, verifier, redirect, state string) (domain.OAuthToken, error) {
	form := url.Values{
		"grant_type": {"authorization_code"}, "client_id": {c.Provider.ClientID},
		"code": {code}, "redirect_uri": {redirect}, "code_verifier": {verifier},
	}
	if c.Provider.StateInTokenRequest {
		form.Set("state", state)
	}
	return c.token(ctx, form)
}

// Refresh renews old. Fields the server omits (refresh token, id token,
// account) are carried over.
func (c Client) Refresh(ctx context.Context, old domain.OAuthToken) (domain.OAuthToken, error) {
	t, err := c.token(ctx, url.Values{
		"grant_type": {"refresh_token"}, "client_id": {c.Provider.ClientID}, "refresh_token": {old.RefreshToken},
	})
	if err != nil {
		return domain.OAuthToken{}, err
	}
	if t.RefreshToken == "" {
		t.RefreshToken = old.RefreshToken
	}
	if t.IDToken == "" {
		t.IDToken = old.IDToken
	}
	if t.AccountID == "" {
		t.AccountID = old.AccountID
	}
	return t, nil
}

func (c Client) token(ctx context.Context, form url.Values) (domain.OAuthToken, error) {
	endpoint := c.TokenURL
	if endpoint == "" {
		endpoint = c.Provider.TokenURL
	}
	body := form.Encode()
	contentType := "application/x-www-form-urlencoded"
	if c.Provider.JSONBody {
		fields := make(map[string]string, len(form))
		for k := range form {
			fields[k] = form.Get(k)
		}
		data, err := json.Marshal(fields)
		if err != nil {
			return domain.OAuthToken{}, err
		}
		body = string(data)
		contentType = "application/json"
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, strings.NewReader(body))
	if err != nil {
		return domain.OAuthToken{}, err
	}
	req.Header.Set("Content-Type", contentType)
	req.Header.Set("Accept", "application/json")
	client := c.HTTP
	if client == nil {
		// A redirect would resend the code, verifier or refresh token to
		// another URL, so it surfaces as a non-2xx error instead.
		client = &http.Client{Timeout: 30 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		}}
	}
	resp, err := client.Do(req)
	if err != nil {
		return domain.OAuthToken{}, fmt.Errorf("token request: %w", err)
	}
	// The body is only read; a close error cannot change the token result.
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode/100 != 2 {
		// The body is not echoed: it can quote the code or a token.
		return domain.OAuthToken{}, fmt.Errorf("token request: HTTP %d", resp.StatusCode)
	}
	var raw struct {
		AccessToken  string `json:"access_token"`
		RefreshToken string `json:"refresh_token"`
		ExpiresIn    int    `json:"expires_in"`
		IDToken      string `json:"id_token"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, maxTokenResponse)).Decode(&raw); err != nil || raw.AccessToken == "" {
		return domain.OAuthToken{}, errors.New("token request: unexpected response")
	}
	t := domain.OAuthToken{AccessToken: raw.AccessToken, RefreshToken: raw.RefreshToken, IDToken: raw.IDToken}
	if raw.ExpiresIn > 0 {
		t.Expiry = c.now().Add(time.Duration(raw.ExpiresIn) * time.Second)
	}
	if c.Provider.ProcessToken != nil {
		c.Provider.ProcessToken(&t)
	}
	return t, nil
}
