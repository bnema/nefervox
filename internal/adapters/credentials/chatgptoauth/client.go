// Package chatgptoauth logs in to ChatGPT with the OAuth flow of OpenAI's
// Codex CLI (PKCE, local callback on localhost:1455) and keeps the token
// fresh. The client id and redirect URI are the ones registered for Codex;
// changing them breaks the flow with invalid_client or redirect_uri_mismatch.
package chatgptoauth

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"time"

	"bnema.dev/nefervox/internal/domain"
)

const (
	defaultAuthURL  = "https://auth.openai.com/oauth/authorize"
	defaultTokenURL = "https://auth.openai.com/oauth/token"
	clientID        = "app_EMoamEEZ73f0CkXaXp7hrann"
	scopes          = "openid profile email offline_access"
)

// Client talks to the OpenAI auth server. The zero value uses production.
type Client struct {
	AuthURL  string
	TokenURL string
	HTTP     *http.Client
	Now      func() time.Time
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
		base = defaultAuthURL
	}
	q := url.Values{
		"response_type":              {"code"},
		"client_id":                  {clientID},
		"redirect_uri":               {redirect},
		"scope":                      {scopes},
		"code_challenge":             {challenge},
		"code_challenge_method":      {"S256"},
		"state":                      {state},
		"id_token_add_organizations": {"true"},
		"codex_cli_simplified_flow":  {"true"},
		// The registered Codex flow expects this legacy originator value.
		"originator": {"zot"},
	}
	return base + "?" + q.Encode()
}

// Exchange swaps an authorization code for a token.
func (c Client) Exchange(ctx context.Context, code, verifier, redirect string) (domain.OAuthToken, error) {
	return c.token(ctx, url.Values{
		"grant_type": {"authorization_code"}, "client_id": {clientID},
		"code": {code}, "redirect_uri": {redirect}, "code_verifier": {verifier},
	})
}

// Refresh renews old. Fields the server omits (refresh token, id token,
// account) are carried over.
func (c Client) Refresh(ctx context.Context, old domain.OAuthToken) (domain.OAuthToken, error) {
	t, err := c.token(ctx, url.Values{
		"grant_type": {"refresh_token"}, "client_id": {clientID}, "refresh_token": {old.RefreshToken},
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
		endpoint = defaultTokenURL
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, strings.NewReader(form.Encode()))
	if err != nil {
		return domain.OAuthToken{}, err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Accept", "application/json")
	client := c.HTTP
	if client == nil {
		client = &http.Client{Timeout: 30 * time.Second}
	}
	resp, err := client.Do(req)
	if err != nil {
		return domain.OAuthToken{}, fmt.Errorf("token request: %w", err)
	}
	defer resp.Body.Close()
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
	if err := json.NewDecoder(resp.Body).Decode(&raw); err != nil || raw.AccessToken == "" {
		return domain.OAuthToken{}, errors.New("token request: unexpected response")
	}
	t := domain.OAuthToken{AccessToken: raw.AccessToken, RefreshToken: raw.RefreshToken, IDToken: raw.IDToken}
	if raw.ExpiresIn > 0 {
		t.Expiry = c.now().Add(time.Duration(raw.ExpiresIn) * time.Second)
	}
	if raw.IDToken != "" {
		t.AccountID = AccountID(raw.IDToken)
	}
	return t, nil
}

// AccountID reads the chatgpt_account_id claim of an id_token JWT. It does
// not verify the signature: the token came straight from the auth server.
func AccountID(idToken string) string {
	parts := strings.Split(idToken, ".")
	if len(parts) < 2 {
		return ""
	}
	payload, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil {
		return ""
	}
	var claims struct {
		Auth struct {
			AccountID string `json:"chatgpt_account_id"`
		} `json:"https://api.openai.com/auth"`
	}
	if json.Unmarshal(payload, &claims) != nil {
		return ""
	}
	return claims.Auth.AccountID
}
