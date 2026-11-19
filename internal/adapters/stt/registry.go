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

	"bnema.dev/nefervox/internal/adapters/config"
	"bnema.dev/nefervox/internal/adapters/credentials/apikey"
	"bnema.dev/nefervox/internal/adapters/credentials/chatgptoauth"
	"bnema.dev/nefervox/internal/adapters/credentials/zutauth"
	"bnema.dev/nefervox/internal/adapters/stt/chatgpt"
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
}

// Provider is one speech-to-text service.
type Provider struct {
	// LoginKind describes how `nefervox login <name>` authenticates.
	LoginKind string
	// Fallback describes credentials used without a nefervox login.
	Fallback string
	New      func(d Deps) (ports.Transcriber, error)
	Login    func(d Deps) ports.Authenticator
}

// Providers maps a config name (provider = <name>) to its provider. The
// name is also the key of its credentials in the store.
var Providers = map[string]Provider{
	"chatgpt": {
		LoginKind: "ChatGPT account (browser)",
		Fallback:  "zut's login",
		New: func(d Deps) (ports.Transcriber, error) {
			// A zut login works until nefervox has its own.
			zut := zutauth.New()
			src := &chatgptoauth.Source{Store: d.Store, Provider: "chatgpt", Fallback: zut}
			// Report a missing login before the user dictates. Offline: a
			// refresh would delay the recording.
			if err := src.LoggedIn(); err != nil && zut.LoggedIn() != nil {
				return nil, err
			}
			return &chatgpt.Transcriber{Credentials: src}, nil
		},
		Login: func(d Deps) ports.Authenticator {
			return &chatgptoauth.Login{Store: d.Store, Provider: "chatgpt", OpenBrowser: d.OpenBrowser, Out: d.Out}
		},
	},
	"openai": {
		LoginKind: "API key",
		Fallback:  "$OPENAI_API_KEY",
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
