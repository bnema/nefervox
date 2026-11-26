// Package chatgptoauth configures the Codex OAuth flow for ChatGPT.
package chatgptoauth

import (
	"encoding/base64"
	"encoding/json"
	"strings"

	"bnema.dev/nefervox/internal/adapters/credentials/oauth"
	"bnema.dev/nefervox/internal/domain"
)

const clientID = "app_EMoamEEZ73f0CkXaXp7hrann"

// Provider is the registered Codex flow. Its redirect must not change.
var Provider = oauth.Provider{
	AuthURL: "https://auth.openai.com/oauth/authorize", TokenURL: "https://auth.openai.com/oauth/token",
	ClientID: clientID, Scopes: "openid profile email offline_access",
	RedirectHost: "localhost", RedirectPort: "1455", RedirectPath: "/auth/callback",
	DisplayName: "ChatGPT", ListenerHint: " (is another Codex login running?)",
	ExtraAuthorizeArgs: map[string]string{
		"id_token_add_organizations": "true", "codex_cli_simplified_flow": "true",
		// The registered Codex flow expects this legacy originator value.
		"originator": "zot",
	},
	ProcessToken: func(t *domain.OAuthToken) { t.AccountID = AccountID(t.IDToken) },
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
