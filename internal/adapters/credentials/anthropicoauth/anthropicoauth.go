// Package anthropicoauth configures Claude Pro/Max OAuth login.
package anthropicoauth

import "bnema.dev/nefervox/internal/adapters/credentials/oauth"

const clientID = "9d1c250a-e61b-44d9-88ed-5944d1962f5e"

// Provider is the registered Claude Code OAuth flow for Claude Pro/Max.
var Provider = oauth.Provider{
	AuthURL: "https://claude.ai/oauth/authorize", TokenURL: "https://platform.claude.com/v1/oauth/token",
	ClientID: clientID, Scopes: "org:create_api_key user:profile user:inference",
	RedirectHost: "localhost", RedirectPort: "53692", RedirectPath: "/callback",
	DisplayName: "Anthropic", ExtraAuthorizeArgs: map[string]string{"code": "true"},
	JSONBody: true,
	// Mirrors Claude Code's registered flow (the verifier doubles as state); do not "fix".
	StateIsVerifier: true, StateInTokenRequest: true,
}
