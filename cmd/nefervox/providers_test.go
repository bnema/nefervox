package main

import (
	"io"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"bnema.dev/nefervox/internal/adapters/config"
)

const fixture = "../../internal/adapters/aibridge/testdata/auth.json"

// stdout runs f and returns what it printed.
func stdout(t *testing.T, f func() error) string {
	t.Helper()
	r, w, err := os.Pipe()
	require.NoError(t, err)
	old := os.Stdout
	os.Stdout = w
	ferr := f()
	os.Stdout = old
	require.NoError(t, w.Close())
	out, err := io.ReadAll(r)
	require.NoError(t, err)
	require.NoError(t, ferr)
	return string(out)
}

// stateWith installs the fixture, written by nefervox before aibridge, as the
// auth.json of a temporary XDG_STATE_HOME.
func stateWith(t *testing.T) string {
	t.Helper()
	data, err := os.ReadFile(fixture)
	require.NoError(t, err)
	state := t.TempDir()
	t.Setenv("XDG_STATE_HOME", state)
	path := filepath.Join(state, "nefervox", "auth.json")
	require.NoError(t, os.MkdirAll(filepath.Dir(path), 0o700))
	require.NoError(t, os.WriteFile(path, data, 0o600))
	return path
}

func TestProvidersReadsExistingAuthFile(t *testing.T) {
	stateWith(t)
	out := stdout(t, func() error { return listProviders(&config.Config{Provider: "chatgpt"}) })
	assert.Regexp(t, `(?m)^  anthropic .*logged in$`, out)
	assert.Regexp(t, `(?m)^\* chatgpt .*logged in$`, out)
	assert.Regexp(t, `(?m)^  openai .*logged in$`, out)
	assert.NotContains(t, out, "not logged in")
}

func TestLogoutKeepsTheOtherLogins(t *testing.T) {
	path := stateWith(t)
	require.NoError(t, fileStore().Delete("anthropic"))
	out := stdout(t, func() error { return listProviders(&config.Config{}) })
	assert.Regexp(t, `(?m)^  anthropic .*not logged in$`, out)
	assert.Regexp(t, `(?m)^  chatgpt .*[^t] logged in$`, out)
	data, err := os.ReadFile(path)
	require.NoError(t, err)
	assert.NotContains(t, string(data), `"anthropic"`)
	assert.Contains(t, string(data), `"chatgpt"`)
}
