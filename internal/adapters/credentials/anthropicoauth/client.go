// Package anthropicoauth configures Claude Pro/Max OAuth login.
package anthropicoauth

import (
	"context"
	"net/http"
	"time"

	"bnema.dev/nefervox/internal/adapters/credentials/oauth"
	"bnema.dev/nefervox/internal/domain"
)

const clientID = "9d1c250a-e61b-44d9-88ed-5944d1962f5e"

// Provider is the registered Claude Code OAuth flow for Claude Pro/Max.
var Provider = oauth.Provider{
	AuthURL: "https://claude.ai/oauth/authorize", TokenURL: "https://platform.claude.com/v1/oauth/token",
	ClientID: clientID, Scopes: "org:create_api_key user:profile user:inference",
	RedirectHost: "localhost", RedirectPort: "53692", RedirectPath: "/callback",
	DisplayName: "Anthropic", ExtraAuthorizeArgs: map[string]string{"code": "true"},
	JSONBody: true, StateIsVerifier: true, StateInTokenRequest: true,
}

// Client talks to the Anthropic OAuth server; zero uses production.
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
