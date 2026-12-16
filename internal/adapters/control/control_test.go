package control

import (
	"net"
	"path/filepath"
	"testing"
	"testing/synctest"
	"time"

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

func TestCommandVerbAndOrder(t *testing.T) {
	dir := t.TempDir()
	p := Paths{Lock: filepath.Join(dir, "l"), Socket: filepath.Join(dir, "s")}
	s, ok, err := Listen(p)
	require.NoError(t, err)
	require.True(t, ok)
	defer s.Close()

	want := make([]domain.Command, 20)
	for i := range want {
		want[i] = []domain.Command{domain.CommandPress, domain.CommandToggle, domain.CommandCancel}[i%3]
		require.NoError(t, Send(p, want[i]), "press %d", i)
	}
	for i, w := range want {
		select {
		case got := <-s.Commands():
			assert.Equal(t, w, got, "press %d", i)
		default:
			t.Fatalf("press %d lost", i)
		}
	}
}

func TestUnknownVerb(t *testing.T) {
	assert.Error(t, Send(Paths{}, domain.Command(99)))
	_, ok := parse("bogus")
	assert.False(t, ok)

	s := &Server{cmds: make(chan domain.Command, queueSize)}
	srv, cli := net.Pipe()
	defer cli.Close()
	go s.handle(srv)
	err := exchange(cli, "bogus")
	assert.Error(t, err)
	assert.NotErrorIs(t, err, ErrBusy)
	assert.Empty(t, s.cmds)
}

func TestFullQueueReportsBusy(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s := &Server{cmds: make(chan domain.Command, queueSize)}
		for range queueSize {
			s.cmds <- domain.CommandPress // the consumer is stalled
		}
		srv, cli := net.Pipe()
		defer cli.Close()
		go s.handle(srv)

		start := time.Now()
		err := exchange(cli, "command")

		assert.ErrorIs(t, err, ErrBusy)
		assert.Equal(t, pushTimeout, time.Since(start))
		assert.Len(t, s.cmds, queueSize)
	})
}
