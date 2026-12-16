package modestate_test

import (
	"os"
	"path/filepath"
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
	assert.ErrorContains(t, err, "banana")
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
	t.Setenv("XDG_STATE_HOME", "/state")
	assert.Equal(t, "/state/nefervox/command-mode", modestate.DefaultPath())
	t.Setenv("XDG_STATE_HOME", "")
	t.Setenv("HOME", "/home/x")
	assert.Equal(t, "/home/x/.local/state/nefervox/command-mode", modestate.DefaultPath())
}
