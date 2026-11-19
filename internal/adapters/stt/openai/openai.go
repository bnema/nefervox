// Package openai transcribes with the OpenAI audio API or any compatible
// endpoint (Groq, a local whisper server...) set by BaseURL.
package openai

import (
	"context"
	"fmt"
	"net/http"
	"os"
	"strings"

	"bnema.dev/nefervox/internal/adapters/stt/upload"
	"bnema.dev/nefervox/internal/domain"
	"bnema.dev/nefervox/internal/ports"
)

// Options configures the endpoint.
type Options struct {
	BaseURL   string // default https://api.openai.com/v1
	Model     string // default gpt-4o-transcribe
	APIKeyEnv string // environment variable holding the key, default OPENAI_API_KEY
	Prompt    string // optional vocabulary hint
	Client    *http.Client
}

// Transcriber implements ports.Transcriber.
type Transcriber struct {
	opts Options
	key  string
}

var _ ports.Transcriber = (*Transcriber)(nil)

// New reads the API key from the environment.
func New(o Options) (*Transcriber, error) {
	if o.BaseURL == "" {
		o.BaseURL = "https://api.openai.com/v1"
	}
	if o.Model == "" {
		o.Model = "gpt-4o-transcribe"
	}
	if o.APIKeyEnv == "" {
		o.APIKeyEnv = "OPENAI_API_KEY"
	}
	key := os.Getenv(o.APIKeyEnv)
	if key == "" {
		return nil, fmt.Errorf("openai: %s is not set", o.APIKeyEnv)
	}
	return &Transcriber{opts: o, key: key}, nil
}

// Transcribe uploads the audio to /audio/transcriptions.
func (t *Transcriber) Transcribe(ctx context.Context, audio domain.Audio, language string) (string, error) {
	h := http.Header{}
	h.Set("Authorization", "Bearer "+t.key)
	text, err := upload.Do(ctx, upload.Request{
		URL:    strings.TrimRight(t.opts.BaseURL, "/") + "/audio/transcriptions",
		Header: h, Audio: audio, Client: t.opts.Client,
		Fields: map[string]string{"model": t.opts.Model, "response_format": "json", "language": language, "prompt": t.opts.Prompt},
	})
	if err != nil {
		return "", fmt.Errorf("openai: %w", err)
	}
	return text, nil
}
