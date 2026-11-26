// Package chatgptoauth configures the Codex OAuth flow for ChatGPT.
package chatgptoauth

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"strings"
	"time"

	"bnema.dev/nefervox/internal/adapters/credentials/oauth"
	"bnema.dev/nefervox/internal/domain"
)

const clientID = "app_EMoamEEZ73f0CkXaXp7hrann"

// Provider is the registered Codex flow. Its redirect must not change.
var Provider = oauth.Provider{
	AuthURL: "https://auth.openai.com/oauth/authorize", TokenURL: "https://auth.openai.com/oauth/token",
	ClientID: clientID, Scopes: "openid profile email offline_access",
	RedirectHost: "localhost", RedirectPort: "1455", RedirectPath: "/auth/callback",
	DisplayName: "ChatGPT", ListenerHint: " (is another Codex/zut login running?)",
	ExtraAuthorizeArgs: map[string]string{"id_token_add_organizations": "true", "codex_cli_simplified_flow": "true", "originator": "zot"},
	ProcessToken:       func(t *domain.OAuthToken) { t.AccountID = AccountID(t.IDToken) },
}

// Client preserves the ChatGPT client configuration API; zero uses production.
type Client struct {
	AuthURL, TokenURL string
	HTTP              *http.Client
	Now               func() time.Time
}

func (c Client) generic() oauth.Client {
	return oauth.Client{Provider: Provider, AuthURL: c.AuthURL, TokenURL: c.TokenURL, HTTP: c.HTTP, Now: c.Now}
}
func (c Client) AuthorizeURL(redirect, challenge, state string) string {
	return c.generic().AuthorizeURL(redirect, challenge, state)
}
func (c Client) Exchange(ctx context.Context, code, verifier, redirect string) (domain.OAuthToken, error) {
	return c.generic().Exchange(ctx, code, verifier, redirect)
}
func (c Client) Refresh(ctx context.Context, old domain.OAuthToken) (domain.OAuthToken, error) {
	return c.generic().Refresh(ctx, old)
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
