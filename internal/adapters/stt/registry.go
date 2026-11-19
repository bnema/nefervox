// Package stt selects a speech-to-text provider by name. Adding a provider
// is one adapter package (most reuse stt/upload) and one Providers entry.
package stt

import (
	"fmt"
	"slices"
	"strings"

	"bnema.dev/nefervox/internal/adapters/config"
	"bnema.dev/nefervox/internal/adapters/credentials/zutauth"
	"bnema.dev/nefervox/internal/adapters/stt/chatgpt"
	"bnema.dev/nefervox/internal/adapters/stt/openai"
	"bnema.dev/nefervox/internal/ports"
)

// Factory builds a provider from the configuration.
type Factory func(cfg *config.Config) (ports.Transcriber, error)

// Providers maps a config name (provider = <name>) to its factory.
var Providers = map[string]Factory{
	"chatgpt": func(*config.Config) (ports.Transcriber, error) {
		return &chatgpt.Transcriber{Credentials: zutauth.New()}, nil
	},
	"openai": func(cfg *config.Config) (ports.Transcriber, error) {
		return openai.New(openai.Options{BaseURL: cfg.OpenAI.BaseURL, Model: cfg.OpenAI.Model, APIKeyEnv: cfg.OpenAI.APIKeyEnv, Prompt: cfg.Prompt})
	},
}

// New returns the provider named name.
func New(name string, cfg *config.Config) (ports.Transcriber, error) {
	f, ok := Providers[name]
	if !ok {
		return nil, fmt.Errorf("unknown provider %q (known: %s)", name, strings.Join(Names(), ", "))
	}
	return f(cfg)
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
