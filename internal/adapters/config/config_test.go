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
