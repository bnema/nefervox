// Package stt lists the speech-to-text providers. Adding one is an adapter
// package (multipart APIs reuse stt/upload) and one Providers entry with its
// transcriber and its login.
package stt

import (
	"errors"
	"fmt"
	"io"
	"os"
	"slices"
	"strings"

	"bnema.dev/libnefer/ai"
	anthropic "bnema.dev/libnefer/ai/stt/anthropic"
	chatgpt "bnema.dev/libnefer/ai/stt/chatgpt"
	"bnema.dev/nefervox/internal/adapters/aibridge"
	"bnema.dev/zerowrap"

	"bnema.dev/nefervox/internal/adapters/config"
	"bnema.dev/nefervox/internal/adapters/credentials/apikey"
	"bnema.dev/nefervox/internal/adapters/stt/openai"
	"bnema.dev/nefervox/internal/domain"
	"bnema.dev/nefervox/internal/ports"
)

// Deps are what providers are built from.
type Deps struct {
	Config      *config.Config
	Store       ports.CredentialStore
	In          io.Reader
	Out         io.Writer
	OpenBrowser func(url string) error
	// Log receives provider diagnostics such as token refresh failures; the
	// zero Logger discards.
	Log zerowrap.Logger
}

// Provider is one speech-to-text service.
type Provider struct {
	// LoginKind describes how `nefervox login <name>` authenticates.
	LoginKind string
	New       func(d Deps) (ports.Transcriber, error)
	Login     func(d Deps) ports.Authenticator
}

// Providers maps a config name (provider = <name>) to its provider. The
// name is also the key of its credentials in the store.
var Providers = map[string]Provider{
	"anthropic": oauthProvider("anthropic", "Claude Pro/Max account (browser)", ai.Claude, func(src ai.CredentialSource) aiTranscriber {
		return &anthropic.Transcriber{Credentials: src}
	}),
	"chatgpt": oauthProvider("chatgpt", "ChatGPT account (browser)", ai.ChatGPT, func(src ai.CredentialSource) aiTranscriber {
		return &chatgpt.Transcriber{Credentials: src}
	}),
	"openai": {
		LoginKind: "API key",
		New: func(d Deps) (ports.Transcriber, error) {
			key, err := apiKey(d, "openai")
			if err != nil {
				return nil, err
			}
			c := d.Config.OpenAI
			return openai.New(openai.Options{BaseURL: c.BaseURL, Model: c.Model, APIKey: key, Prompt: d.Config.Prompt})
		},
		Login: func(d Deps) ports.Authenticator {
			return &apikey.Login{Store: d.Store, Provider: "openai", Hint: "Create a key at https://platform.openai.com/api-keys", In: d.In, Out: d.Out}
		},
	},
}

type aiTranscriber interface {
	ai.Transcriber
	ai.StreamTranscriber
}

// oauthProvider is a subscription provider served by the ai module. name is
// the CLI and auth.json name; errors say "run nefervox login <name>".
func oauthProvider(name, kind string, p ai.Provider, transcriber func(ai.CredentialSource) aiTranscriber) Provider {
	return Provider{
		LoginKind: kind,
		New: func(d Deps) (ports.Transcriber, error) {
			src, err := aibridge.NewSource(&aibridge.AIStore{Inner: d.Store}, p, d.Log)
			if err != nil {
				return nil, err
			}
			// Report a missing login before the user dictates. Offline: a
			// refresh would delay the recording.
			if err := src.LoggedIn(); err != nil {
				return nil, aibridge.MapErrorFor(err, name)
			}
			return &aibridge.StreamingTranscriber{Inner: transcriber(src), CLIName: name}, nil
		},
		Login: func(d Deps) ports.Authenticator {
			login, err := aibridge.NewLogin(&aibridge.AIStore{Inner: d.Store}, p, d.OpenBrowser, d.Out)
			if err != nil {
				panic(err) // p is one of the two built-in providers
			}
			return &aibridge.Authenticator{Inner: login, CLIName: name}
		},
	}
}

// apiKey prefers the environment variable named in openai.api-key-env,
// then the stored login.
func apiKey(d Deps, provider string) (string, error) {
	env := d.Config.OpenAI.APIKeyEnv
	if env == "" {
		env = "OPENAI_API_KEY"
	}
	if k := os.Getenv(env); k != "" {
		return k, nil
	}
	c, err := d.Store.Get(provider)
	if errors.Is(err, domain.ErrNotLoggedIn) || err == nil && c.APIKey == "" {
		return "", fmt.Errorf("%w: run nefervox login %s, or set %s", domain.ErrNotLoggedIn, provider, env)
	}
	return c.APIKey, err
}

// Lookup returns the provider named name.
func Lookup(name string) (Provider, error) {
	p, ok := Providers[name]
	if !ok {
		return Provider{}, fmt.Errorf("unknown provider %q (known: %s)", name, strings.Join(Names(), ", "))
	}
	return p, nil
}

// Names lists the provider names, sorted.
func Names() []string {
	names := make([]string, 0, len(Providers))
	for n := range Providers {
		names = append(names, n)
	}
	slices.Sort(names)
	return names
}
