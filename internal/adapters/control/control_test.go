package control

import (
	"io"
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
	assert.Equal(t, domain.CommandToggle, (<-s.Commands()).Cmd)
	require.NoError(t, Send(p, domain.CommandCancel))
	assert.Equal(t, domain.CommandCancel, (<-s.Commands()).Cmd)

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
			assert.Equal(t, w, got.Cmd, "press %d", i)
		default:
			t.Fatalf("press %d lost", i)
		}
	}
}

func TestUnknownVerb(t *testing.T) {
	assert.Error(t, Send(Paths{}, domain.Command(99)))
	_, ok := parse("bogus")
	assert.False(t, ok)

	s := newServer(nil, nil, "")
	srv, cli := net.Pipe()
	defer cli.Close()
	go s.handle(srv, time.Now())
	err := exchange(cli, "bogus")
	assert.Error(t, err)
	assert.NotErrorIs(t, err, ErrBusy)
	assert.Empty(t, s.cmds)
}

func TestFullQueueReportsBusy(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s := newServer(nil, nil, "")
		for range queueSize {
			s.cmds <- domain.Press{Cmd: domain.CommandPress} // the consumer is stalled
		}
		srv, cli := net.Pipe()
		defer cli.Close()
		go s.handle(srv, time.Now())

		start := time.Now()
		err := exchange(cli, "command")

		assert.ErrorIs(t, err, ErrBusy)
		assert.Equal(t, pushTimeout, time.Since(start))
		assert.Len(t, s.cmds, queueSize)
	})
}

// A press accepted while the handler is busy with a slow connection keeps its
// accept-time stamp. Connections are in-memory pipes: enqueue is the stamping
// step accept runs for every accepted connection.
func TestPressKeepsAcceptTimeWhileHandlerIsBlocked(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s := newServer(nil, nil, "")
		go s.drain()
		defer close(s.pending)

		// A client that never sends a line holds the handler until readTimeout.
		slowSrv, slowCli := net.Pipe()
		defer slowCli.Close()
		go func() { _, _ = io.Copy(io.Discard, slowCli) }() // takes the "unknown" reply
		s.enqueue(slowSrv)
		synctest.Wait()

		time.Sleep(100 * time.Millisecond)
		arrived := time.Now()
		fastSrv, fastCli := net.Pipe()
		defer fastCli.Close()
		s.enqueue(fastSrv)
		go func() { _ = exchange(fastCli, "command") }()
		synctest.Wait() // the handler is still blocked on the slow client

		select {
		case <-s.Commands():
			t.Fatal("delivered before the slow connection finished")
		default:
		}
		time.Sleep(readTimeout) // the slow read times out; the fast press is handled
		synctest.Wait()

		got := <-s.Commands()
		assert.Equal(t, domain.CommandPress, got.Cmd)
		assert.Equal(t, arrived, got.At, "stamped at accept, not at handling")
		assert.True(t, time.Now().After(got.At))
	})
}
