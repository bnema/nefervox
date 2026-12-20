// Package config loads ~/.config/nefervox/config (flat key = value, kvconf).
package config

import (
	"errors"
	"fmt"
	"io/fs"
	"time"

	"bnema.dev/kvconf"
	"bnema.dev/libnefer/control"

	"bnema.dev/nefervox/internal/domain"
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
	// Recorder overrides the capture command; it writes raw s16le mono 24 kHz to stdout.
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
	// CommandWindowMS is the longest gap in milliseconds between two command
	// presses that still toggles the mode; a longer gap finishes the command.
	// Load clamps it to MinCommandWindowMS..MaxCommandWindowMS.
	CommandWindowMS int `kv:"command-window-ms"`
	// LogLevel is info or debug. debug also logs transcripts, tool
	// arguments and results, and full error text.
	LogLevel string `kv:"log-level" oneof:"info|debug"`
	OpenAI   OpenAI
	Agent    AgentConfig `kv:"agent"`
}

// Bounds and default of CommandWindowMS.
const (
	MinCommandWindowMS     = 150
	MaxCommandWindowMS     = 1500
	DefaultCommandWindowMS = int(domain.DefaultCommandWindow / time.Millisecond)
)

// CommandWindow is the press window as a duration.
func (c *Config) CommandWindow() time.Duration {
	return time.Duration(c.CommandWindowMS) * time.Millisecond
}

// clampCommandWindow forces CommandWindowMS into range and reports it.
func (c *Config) clampCommandWindow() []kvconf.Warning {
	lo, hi := MinCommandWindowMS, MaxCommandWindowMS
	switch {
	case c.CommandWindowMS < lo:
		c.CommandWindowMS = lo
	case c.CommandWindowMS > hi:
		c.CommandWindowMS = hi
	default:
		return nil
	}
	// kvconf does not expose the entry's line: this is a range check on the
	// decoded value, so Line stays 0.
	return []kvconf.Warning{{Key: "command-window-ms", Msg: fmt.Sprintf("range check: must be between %d and %d, using %d", lo, hi, c.CommandWindowMS)}}
}

// OpenAI configures the openai provider (and compatible endpoints).
type OpenAI struct {
	BaseURL   string `kv:"openai.base-url"`
	Model     string `kv:"openai.model"`
	APIKeyEnv string `kv:"openai.api-key-env"`
}

// AgentConfig configures voice commands.
type AgentConfig struct {
	Provider         string        `kv:"provider" oneof:"chatgpt|anthropic"`
	Model            string        `kv:"model"`
	DesktopTimeout   time.Duration `kv:"desktop-timeout" min:"30s" max:"15m"`
	HeadlessTimeout  time.Duration `kv:"headless-timeout" min:"10s" max:"10m"`
	SessionGap       time.Duration `kv:"session-gap" min:"30s" max:"1h"`
	SessionRetention time.Duration `kv:"session-retention" min:"24h" max:"8760h"`
	// Highlight is how long a desktop highlight stays after the summary.
	Highlight time.Duration `kv:"highlight" min:"1s" max:"60s"`
	// ConfirmTimeout is how long a confirmation prompt waits for the command key.
	ConfirmTimeout time.Duration `kv:"confirm-timeout" min:"5s" max:"2m"`
	// DesktopSession is the NeferWL session that desktop commands control.
	DesktopSession  SessionID `kv:"desktop-session"`
	Hands           string    `kv:"hands" oneof:"off|confirm|yolo"`
	LaunchTerminals bool      `kv:"launch-terminals"`
}

// SessionID is a NeferWL session id: 1 to 32 characters from [a-z0-9-],
// not starting with '-'.
type SessionID string

// UnmarshalText implements encoding.TextUnmarshaler.
func (s *SessionID) UnmarshalText(text []byte) error {
	id, err := control.ParseSessionID(string(text))
	if err != nil {
		return kvconf.ValueError(fmt.Sprintf("must be 1 to %d characters from a-z, 0-9 and '-', not starting with '-'", control.MaxSessionIDLen))
	}
	*s = SessionID(id)
	return nil
}

// AgentProvider resolves the chat provider independently of speech-to-text.
func (c *Config) AgentProvider() string {
	if c.Agent.Provider != "" {
		return c.Agent.Provider
	}
	switch c.Provider {
	case "chatgpt", "anthropic":
		return c.Provider
	default:
		return "chatgpt"
	}
}

// AgentModel returns the configured model or the provider's default.
func (c *Config) AgentModel() string {
	if c.Agent.Model != "" {
		return c.Agent.Model
	}
	if c.AgentProvider() == "anthropic" {
		return "claude-sonnet-5-5"
	}
	return "gpt-5.5"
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
	c.CommandWindowMS = DefaultCommandWindowMS
	c.LogLevel = "info"
	c.Agent.DesktopTimeout = 10 * time.Minute
	c.Agent.HeadlessTimeout = 2 * time.Minute
	c.Agent.SessionGap = 5 * time.Minute
	c.Agent.SessionRetention = 720 * time.Hour
	c.Agent.Highlight = 6 * time.Second
	c.Agent.ConfirmTimeout = 15 * time.Second
	c.Agent.DesktopSession = "desktop"
	c.Agent.Hands = "confirm"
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
	if c != nil {
		warns = append(warns, c.clampCommandWindow()...)
	}
	return c, warns, err
}
