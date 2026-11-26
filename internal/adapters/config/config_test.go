package config

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"
)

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
