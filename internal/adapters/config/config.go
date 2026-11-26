// Package config loads ~/.config/nefervox/config (flat key = value, kvconf).
package config

import (
	"errors"
	"io/fs"
	"time"

	"bnema.dev/kvconf"
)

// Config is the user configuration. Every key is optional.
type Config struct {
	// Live types streaming transcripts as they arrive.
	Live bool `kv:"live"`
	// Provider names the speech-to-text adapter (see stt.Providers).
	Provider string `kv:"provider"`
	// Language is an ISO-639-1 hint such as fr or en; empty detects it.
	Language string `kv:"language"`
	// Prompt is a vocabulary hint for providers that accept one.
	Prompt string `kv:"prompt"`
	// Output is type (virtual keyboard) or clipboard.
	Output      string        `kv:"output" oneof:"type|clipboard"`
	MaxDuration time.Duration `kv:"max-duration" max:"30m"`
	Timeout     time.Duration `kv:"timeout" max:"10m"`
	// Recorder overrides the capture command; it writes raw s16le mono 16 kHz to stdout.
	Recorder []string `kv:"recorder"`
	// Typing is natural (random, human-like pace) or instant.
	Typing string `kv:"typing" oneof:"natural|instant"`
	// TypingMax caps how long natural typing takes for one dictation.
	TypingMax time.Duration `kv:"typing.max-duration" max:"30s"`
	// TypeDelay is the pause between typed characters (the shortest one
	// when typing is natural).
	TypeDelay time.Duration `kv:"type-delay" min:"0" max:"100ms"`
	// TrailingSpace appends a space after each dictation.
	TrailingSpace bool `kv:"trailing-space"`
	// Position is the overlay edge: bottom or top.
	Position string `kv:"overlay.position" oneof:"bottom|top"`
	OpenAI   OpenAI
}

// OpenAI configures the openai provider (and compatible endpoints).
type OpenAI struct {
	BaseURL   string `kv:"openai.base-url"`
	Model     string `kv:"openai.model"`
	APIKeyEnv string `kv:"openai.api-key-env"`
}

// SetDefaults is called by kvconf before decoding.
func (c *Config) SetDefaults() {
	c.Live = true
	c.Provider = "chatgpt"
	c.Output = "type"
	c.MaxDuration = 5 * time.Minute
	c.Timeout = 60 * time.Second
	c.Typing = "natural"
	c.TypingMax = 1500 * time.Millisecond
	c.TypeDelay = 2 * time.Millisecond
	c.TrailingSpace = true
	c.Position = "bottom"
}

// Load reads the config file; a missing file gives the defaults.
func Load() (*Config, []kvconf.Warning, error) {
	path, err := kvconf.DefaultPath("nefervox", "config")
	if err != nil {
		return nil, nil, err
	}
	c, warns, err := kvconf.Load[Config](path, kvconf.Options{})
	if errors.Is(err, fs.ErrNotExist) {
		c = &Config{}
		c.SetDefaults()
		return c, nil, nil
	}
	return c, warns, err
}
