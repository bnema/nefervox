package config

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

// Out-of-range values warn and keep the default.
func TestTypeDelayBounds(t *testing.T) {
	for _, tc := range []struct {
		value string
		want  time.Duration
		warn  string
	}{{"0", 0, ""}, {"2ms", 2 * time.Millisecond, ""}, {"-1s", 2 * time.Millisecond, "at least 0"}, {"200ms", 2 * time.Millisecond, "at most 100ms"}} {
		t.Run(tc.value, func(t *testing.T) {
			dir := t.TempDir()
			t.Setenv("XDG_CONFIG_HOME", dir)
			require.NoError(t, os.MkdirAll(filepath.Join(dir, "nefervox"), 0700))
			require.NoError(t, os.WriteFile(filepath.Join(dir, "nefervox", "config"), []byte("type-delay = "+tc.value+"\n"), 0600))
			cfg, warns, err := Load()
			require.NoError(t, err)
			require.Equal(t, tc.want, cfg.TypeDelay, "type-delay %s", tc.value)
			if tc.warn == "" {
				require.Empty(t, warns)
				return
			}
			require.Len(t, warns, 1)
			require.Equal(t, "type-delay", warns[0].Key)
			require.Contains(t, warns[0].Msg, tc.warn)
		})
	}
}

func TestLiveDefaultAndOverride(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", dir)
	cfg, _, err := Load()
	require.NoError(t, err)
	require.True(t, cfg.Live)
	require.NoError(t, os.MkdirAll(filepath.Join(dir, "nefervox"), 0700))
	require.NoError(t, os.WriteFile(filepath.Join(dir, "nefervox", "config"), []byte("live = false\n"), 0600))
	cfg, warnings, err := Load()
	require.NoError(t, err)
	require.Empty(t, warnings)
	require.False(t, cfg.Live)
}

func TestCommandWindow(t *testing.T) {
	for _, tc := range []struct {
		name  string
		file  string
		want  int
		warns bool
	}{
		{"default", "", 400, false},
		{"in range", "command-window-ms = 700\n", 700, false},
		{"lower bound", "command-window-ms = 150\n", 150, false},
		{"upper bound", "command-window-ms = 1500\n", 1500, false},
		{"below range", "command-window-ms = 50\n", 150, true},
		{"above range", "command-window-ms = 5000\n", 1500, true},
		{"negative", "command-window-ms = -1\n", 150, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			t.Setenv("XDG_CONFIG_HOME", dir)
			require.NoError(t, os.MkdirAll(filepath.Join(dir, "nefervox"), 0700))
			require.NoError(t, os.WriteFile(filepath.Join(dir, "nefervox", "config"), []byte(tc.file), 0600))
			cfg, warns, err := Load()
			require.NoError(t, err)
			require.Equal(t, tc.want, cfg.CommandWindowMS)
			require.Equal(t, time.Duration(tc.want)*time.Millisecond, cfg.CommandWindow())
			if !tc.warns {
				require.Empty(t, warns)
				return
			}
			require.Len(t, warns, 1)
			require.Equal(t, "command-window-ms", warns[0].Key)
			require.Zero(t, warns[0].Line, "a range check is not tied to a line")
			require.Contains(t, warns[0].Msg, "range check")
		})
	}
}

func TestCommandWindowDefaultWithoutFile(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	cfg, warns, err := Load()
	require.NoError(t, err)
	require.Empty(t, warns)
	require.Equal(t, 400*time.Millisecond, cfg.CommandWindow())
}

func TestAgentConfig(t *testing.T) {
	for _, tc := range []struct {
		name, file, provider, model string
	}{
		{"defaults", "", "chatgpt", "gpt-5.5"},
		{"inherit anthropic", "provider = anthropic\n", "anthropic", "claude-sonnet-5-5"},
		{"openai fallback", "provider = openai\n", "chatgpt", "gpt-5.5"},
		{"override", "agent.provider = anthropic\nagent.model = m\n", "anthropic", "m"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			t.Setenv("XDG_CONFIG_HOME", dir)
			if tc.file != "" {
				path := filepath.Join(dir, "nefervox", "config")
				require.NoError(t, os.MkdirAll(filepath.Dir(path), 0700))
				require.NoError(t, os.WriteFile(path, []byte(tc.file), 0600))
			}
			cfg, warns, err := Load()
			require.NoError(t, err)
			require.Equal(t, tc.provider, cfg.AgentProvider())
			require.Equal(t, tc.model, cfg.AgentModel())
			require.Empty(t, warns)
		})
	}
}

func TestAgentModeTimeoutConfig(t *testing.T) {
	const desktopDefault, headlessDefault = 10 * time.Minute, 2 * time.Minute
	for _, tc := range []struct {
		name, file        string
		desktop, headless time.Duration
		warn              string
	}{
		{"defaults", "", desktopDefault, headlessDefault, ""},
		{"minima", "agent.desktop-timeout = 30s\nagent.headless-timeout = 10s\n", 30 * time.Second, 10 * time.Second, ""},
		{"maxima", "agent.desktop-timeout = 15m\nagent.headless-timeout = 10m\n", 15 * time.Minute, 10 * time.Minute, ""},
		{"desktop too short", "agent.desktop-timeout = 29s\n", desktopDefault, headlessDefault, "agent.desktop-timeout"},
		{"desktop too long", "agent.desktop-timeout = 901s\n", desktopDefault, headlessDefault, "agent.desktop-timeout"},
		{"headless too short", "agent.headless-timeout = 9s\n", desktopDefault, headlessDefault, "agent.headless-timeout"},
		{"headless too long", "agent.headless-timeout = 601s\n", desktopDefault, headlessDefault, "agent.headless-timeout"},
		{"old key", "agent.timeout = 30s\n", desktopDefault, headlessDefault, "agent.timeout"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			t.Setenv("XDG_CONFIG_HOME", dir)
			path := filepath.Join(dir, "nefervox", "config")
			require.NoError(t, os.MkdirAll(filepath.Dir(path), 0700))
			require.NoError(t, os.WriteFile(path, []byte(tc.file), 0600))
			cfg, warns, err := Load()
			require.NoError(t, err)
			require.Equal(t, tc.desktop, cfg.Agent.DesktopTimeout)
			require.Equal(t, tc.headless, cfg.Agent.HeadlessTimeout)
			if tc.warn == "" {
				require.Empty(t, warns)
			} else {
				require.Len(t, warns, 1)
				require.Equal(t, tc.warn, warns[0].Key)
			}
		})
	}
}

// Invalid desktop settings warn and keep their defaults.
func TestAgentDesktopConfig(t *testing.T) {
	const (
		highlight = 6 * time.Second
		confirm   = 15 * time.Second
		session   = SessionID("desktop")
	)
	for _, tc := range []struct {
		name, file string
		highlight  time.Duration
		confirm    time.Duration
		session    SessionID
		warn, msg  string
	}{
		{"defaults", "", highlight, confirm, session, "", ""},
		{"override", "agent.highlight = 3s\nagent.confirm-timeout = 30s\nagent.desktop-session = work-2\n", 3 * time.Second, 30 * time.Second, "work-2", "", ""},
		{"lower bounds", "agent.highlight = 1s\nagent.confirm-timeout = 5s\n", time.Second, 5 * time.Second, session, "", ""},
		{"upper bounds", "agent.highlight = 60s\nagent.confirm-timeout = 2m\nagent.desktop-session = abcdefghijklmnopqrstuvwxyz012345\n", time.Minute, 2 * time.Minute, "abcdefghijklmnopqrstuvwxyz012345", "", ""},
		{"highlight too short", "agent.highlight = 500ms\n", highlight, confirm, session, "agent.highlight", "at least 1s"},
		{"highlight too long", "agent.highlight = 61s\n", highlight, confirm, session, "agent.highlight", "at most 60s"},
		{"confirm too short", "agent.confirm-timeout = 4s\n", highlight, confirm, session, "agent.confirm-timeout", "at least 5s"},
		{"confirm too long", "agent.confirm-timeout = 3m\n", highlight, confirm, session, "agent.confirm-timeout", "at most 2m"},
		{"session uppercase", "agent.desktop-session = Desktop\n", highlight, confirm, session, "agent.desktop-session", "a-z, 0-9"},
		{"session leading dash", "agent.desktop-session = -x\n", highlight, confirm, session, "agent.desktop-session", "not starting with '-'"},
		{"session too long", "agent.desktop-session = abcdefghijklmnopqrstuvwxyz0123456\n", highlight, confirm, session, "agent.desktop-session", "1 to 32"},
		{"session path", "agent.desktop-session = ../x\n", highlight, confirm, session, "agent.desktop-session", "a-z, 0-9"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			t.Setenv("XDG_CONFIG_HOME", dir)
			path := filepath.Join(dir, "nefervox", "config")
			require.NoError(t, os.MkdirAll(filepath.Dir(path), 0700))
			require.NoError(t, os.WriteFile(path, []byte(tc.file), 0600))
			cfg, warns, err := Load()
			require.NoError(t, err)
			require.Equal(t, tc.highlight, cfg.Agent.Highlight)
			require.Equal(t, tc.confirm, cfg.Agent.ConfirmTimeout)
			require.Equal(t, tc.session, cfg.Agent.DesktopSession)
			if tc.warn == "" {
				require.Empty(t, warns)
				return
			}
			require.Len(t, warns, 1)
			require.Equal(t, tc.warn, warns[0].Key)
			require.Contains(t, warns[0].Msg, tc.msg)
		})
	}
}

func TestLogLevel(t *testing.T) {
	for _, tc := range []struct {
		name, file, want string
		warns            bool
	}{
		{"default", "", "info", false},
		{"debug", "log-level = debug\n", "debug", false},
		{"invalid", "log-level = trace\n", "info", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			t.Setenv("XDG_CONFIG_HOME", dir)
			require.NoError(t, os.MkdirAll(filepath.Join(dir, "nefervox"), 0700))
			require.NoError(t, os.WriteFile(filepath.Join(dir, "nefervox", "config"), []byte(tc.file), 0600))
			cfg, warns, err := Load()
			require.NoError(t, err)
			require.Equal(t, tc.want, cfg.LogLevel)
			if !tc.warns {
				require.Empty(t, warns)
				return
			}
			require.Len(t, warns, 1)
			require.Equal(t, "log-level", warns[0].Key)
		})
	}
}

func TestAgentHands(t *testing.T) {
	for _, tt := range []struct {
		value, want string
		warning     bool
	}{{"", "confirm", false}, {"confirm", "confirm", false}, {"off", "off", false}, {"yolo", "yolo", false}, {"invalid", "confirm", true}} {
		t.Run(tt.value, func(t *testing.T) {
			dir := t.TempDir()
			t.Setenv("XDG_CONFIG_HOME", dir)
			if tt.value != "" {
				path := filepath.Join(dir, "nefervox", "config")
				require.NoError(t, os.MkdirAll(filepath.Dir(path), 0700))
				require.NoError(t, os.WriteFile(path, []byte("agent.hands = "+tt.value+"\n"), 0600))
			}
			cfg, warnings, err := Load()
			require.NoError(t, err)
			require.Equal(t, tt.want, cfg.Agent.Hands)
			if tt.warning {
				require.Len(t, warnings, 1)
				require.Equal(t, "agent.hands", warnings[0].Key)
			} else {
				require.Empty(t, warnings)
			}
		})
	}
}

func TestLaunchTerminals(t *testing.T) {
	for _, tc := range []struct {
		value string
		want  bool
	}{{"", false}, {"off", false}, {"on", true}} {
		t.Run(tc.value, func(t *testing.T) {
			dir := t.TempDir()
			t.Setenv("XDG_CONFIG_HOME", dir)
			if tc.value != "" {
				path := filepath.Join(dir, "nefervox", "config")
				require.NoError(t, os.MkdirAll(filepath.Dir(path), 0700))
				require.NoError(t, os.WriteFile(path, []byte("agent.launch-terminals = "+tc.value+"\n"), 0600))
			}
			cfg, warnings, err := Load()
			require.NoError(t, err)
			require.Empty(t, warnings)
			require.Equal(t, tc.want, cfg.Agent.LaunchTerminals)
		})
	}
}

func TestAgentSessionConfig(t *testing.T) {
	const gapDefault, retentionDefault = 5 * time.Minute, 720 * time.Hour
	for _, tc := range []struct {
		name, file     string
		gap, retention time.Duration
		warn           string
	}{
		{"defaults", "", gapDefault, retentionDefault, ""},
		{"minima", "agent.session-gap = 30s\nagent.session-retention = 24h\n", 30 * time.Second, 24 * time.Hour, ""},
		{"maxima", "agent.session-gap = 1h\nagent.session-retention = 8760h\n", time.Hour, 8760 * time.Hour, ""},
		{"gap too short", "agent.session-gap = 29s\n", gapDefault, retentionDefault, "agent.session-gap"},
		{"gap too long", "agent.session-gap = 3601s\n", gapDefault, retentionDefault, "agent.session-gap"},
		{"retention too short", "agent.session-retention = 23h\n", gapDefault, retentionDefault, "agent.session-retention"},
		{"retention too long", "agent.session-retention = 8761h\n", gapDefault, retentionDefault, "agent.session-retention"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			t.Setenv("XDG_CONFIG_HOME", dir)
			if tc.file != "" {
				path := filepath.Join(dir, "nefervox", "config")
				require.NoError(t, os.MkdirAll(filepath.Dir(path), 0700))
				require.NoError(t, os.WriteFile(path, []byte(tc.file), 0600))
			}
			cfg, warns, err := Load()
			require.NoError(t, err)
			require.Equal(t, tc.gap, cfg.Agent.SessionGap)
			require.Equal(t, tc.retention, cfg.Agent.SessionRetention)
			if tc.warn == "" {
				require.Empty(t, warns)
			} else {
				require.Len(t, warns, 1)
				require.Equal(t, tc.warn, warns[0].Key)
			}
		})
	}
}
