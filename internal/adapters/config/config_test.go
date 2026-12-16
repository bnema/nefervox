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
		timeout                     time.Duration
		warn                        bool
	}{
		{"defaults", "", "chatgpt", "gpt-5.5", 2 * time.Minute, false},
		{"inherit anthropic", "provider = anthropic\n", "anthropic", "claude-sonnet-5-5", 2 * time.Minute, false},
		{"openai fallback", "provider = openai\n", "chatgpt", "gpt-5.5", 2 * time.Minute, false},
		{"override", "agent.provider = anthropic\nagent.model = m\nagent.timeout = 30s\n", "anthropic", "m", 30 * time.Second, false},
		// kvconf rejects 1h and retains the 2m default.
		{"out of range", "agent.timeout = 1h\n", "chatgpt", "gpt-5.5", 2 * time.Minute, true},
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
			require.Equal(t, tc.timeout, cfg.Agent.Timeout)
			if tc.warn {
				require.Len(t, warns, 1)
				require.Equal(t, "agent.timeout", warns[0].Key)
			} else {
				require.Empty(t, warns)
			}
		})
	}
}
