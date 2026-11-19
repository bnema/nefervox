package control

import (
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"bnema.dev/nefervox/internal/domain"
)

func TestSingleInstanceAndCommands(t *testing.T) {
	dir := t.TempDir()
	p := Paths{Lock: filepath.Join(dir, "l"), Socket: filepath.Join(dir, "s")}
	s, ok, err := Listen(p)
	require.NoError(t, err)
	require.True(t, ok)

	_, ok, err = Listen(p)
	require.NoError(t, err)
	assert.False(t, ok, "second instance must not get the lock")

	require.NoError(t, Send(p, domain.CommandToggle))
	assert.Equal(t, domain.CommandToggle, <-s.Commands())
	require.NoError(t, Send(p, domain.CommandCancel))
	assert.Equal(t, domain.CommandCancel, <-s.Commands())

	require.NoError(t, s.Close())
	s2, ok, err := Listen(p)
	require.NoError(t, err)
	assert.True(t, ok, "lock is free after Close")
	require.NoError(t, s2.Close())
}

func TestSendWithoutInstance(t *testing.T) {
	dir := t.TempDir()
	err := Send(Paths{Lock: filepath.Join(dir, "l"), Socket: filepath.Join(dir, "s")}, domain.CommandToggle)
	assert.ErrorIs(t, err, ErrNotRunning)
}
