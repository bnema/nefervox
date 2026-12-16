package modestate_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"bnema.dev/nefervox/internal/adapters/modestate"
	"bnema.dev/nefervox/internal/domain"
)

func newStore(t *testing.T) *modestate.Store {
	return &modestate.Store{Path: filepath.Join(t.TempDir(), "nefervox", "command-mode")}
}

func TestLoadMissing(t *testing.T) {
	mode, err := newStore(t).Load()
	require.NoError(t, err)
	assert.Equal(t, domain.ModeDesktop, mode)
}

func TestRoundTrip(t *testing.T) {
	for _, want := range []domain.CommandMode{domain.ModeHeadless, domain.ModeDesktop} {
		s := newStore(t)
		require.NoError(t, s.Save(want))
		got, err := s.Load()
		require.NoError(t, err)
		assert.Equal(t, want, got)
		data, err := os.ReadFile(s.Path)
		require.NoError(t, err)
		assert.Equal(t, want.String()+"\n", string(data))
	}
}

func TestLoadGarbage(t *testing.T) {
	s := newStore(t)
	require.NoError(t, os.MkdirAll(filepath.Dir(s.Path), 0o700))
	require.NoError(t, os.WriteFile(s.Path, []byte("banana\n"), 0o600))
	mode, err := s.Load()
	assert.Equal(t, domain.ModeDesktop, mode)
	require.Error(t, err)
	assert.NotContains(t, err.Error(), "banana", "the content must not leak into the error")
	assert.ErrorContains(t, err, s.Path)
	assert.ErrorContains(t, err, "7 bytes")
}

func TestLoadOversizeFile(t *testing.T) {
	s := newStore(t)
	require.NoError(t, os.MkdirAll(filepath.Dir(s.Path), 0o700))
	require.NoError(t, os.WriteFile(s.Path, []byte(strings.Repeat("secret", 1000)), 0o600))
	mode, err := s.Load()
	assert.Equal(t, domain.DefaultCommandMode, mode)
	require.Error(t, err)
	assert.NotContains(t, err.Error(), "secret")
	assert.ErrorContains(t, err, "longer than 32 bytes")
}

func TestSaveFileMode(t *testing.T) {
	s := newStore(t)
	require.NoError(t, s.Save(domain.ModeHeadless))
	info, err := os.Stat(s.Path)
	require.NoError(t, err)
	assert.Equal(t, os.FileMode(0o600), info.Mode().Perm())
}

func TestSaveRejectsNone(t *testing.T) {
	s := newStore(t)
	assert.Error(t, s.Save(domain.ModeNone))
	_, err := os.Stat(s.Path)
	assert.ErrorIs(t, err, os.ErrNotExist)
}

func TestDefaultPath(t *testing.T) {
	for _, tc := range []struct {
		name, xdg, home, want string
		fails                 bool
	}{
		{"xdg", "/state", "/home/x", "/state/nefervox/command-mode", false},
		{"no xdg", "", "/home/x", "/home/x/.local/state/nefervox/command-mode", false},
		{"relative xdg", "state", "/home/x", "/home/x/.local/state/nefervox/command-mode", false},
		{"relative xdg, no home", "state", "", "", true},
		{"no xdg, no home", "", "", "", true},
		{"no xdg, relative home", "", "home", "", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("XDG_STATE_HOME", tc.xdg)
			t.Setenv("HOME", tc.home)
			got, err := modestate.DefaultPath()
			if tc.fails {
				assert.Error(t, err)
				assert.Empty(t, got)
				_, nerr := modestate.New()
				assert.Error(t, nerr)
				return
			}
			require.NoError(t, err)
			assert.Equal(t, tc.want, got)
		})
	}
}
