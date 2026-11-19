// Package chatgpt transcribes with ChatGPT's dictation endpoint, the one the
// ChatGPT apps use, with a ChatGPT login instead of an API key. The endpoint
// is private and undocumented; OpenAI keeps the audio for 30 days.
package chatgpt

import (
	"context"
	"fmt"
	"net/http"
	"strings"

	"bnema.dev/nefervox/internal/adapters/stt/upload"
	"bnema.dev/nefervox/internal/domain"
	"bnema.dev/nefervox/internal/ports"
)

// DefaultBaseURL is the ChatGPT backend.
const DefaultBaseURL = "https://chatgpt.com/backend-api"

// Transcriber implements ports.Transcriber.
type Transcriber struct {
	Credentials ports.CredentialSource
	BaseURL     string
	Client      *http.Client
}

var _ ports.Transcriber = (*Transcriber)(nil)

// Transcribe uploads the audio to /transcribe.
func (t *Transcriber) Transcribe(ctx context.Context, audio domain.Audio, language string) (string, error) {
	cred, err := t.Credentials.Credential(ctx)
	if err != nil {
		return "", err
	}
	base := t.BaseURL
	if base == "" {
		base = DefaultBaseURL
	}
	h := http.Header{}
	h.Set("Authorization", "Bearer "+cred.AccessToken)
	if cred.AccountID != "" {
		h.Set("ChatGPT-Account-Id", cred.AccountID)
	}
	h.Set("User-Agent", "codex-cli") // the endpoint expects a Codex client
	text, err := upload.Do(ctx, upload.Request{
		URL:    strings.TrimRight(base, "/") + "/transcribe",
		Header: h, Audio: audio, Client: t.Client,
		Fields: map[string]string{"language": language},
	})
	if err != nil {
		return "", fmt.Errorf("chatgpt: %w", err)
	}
	return text, nil
}
