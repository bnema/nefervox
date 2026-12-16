package control

import (
	"io"
	"net"
	"path/filepath"
	"strings"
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

// serve runs handle on one end of a pipe and returns the client end.
func serve(s *Server, at time.Time) net.Conn {
	srv, cli := net.Pipe()
	go s.handle(srv, at)
	return cli
}

func TestUnknownVerb(t *testing.T) {
	assert.Error(t, Send(Paths{}, domain.Command(99)))
	_, ok := parse("bogus")
	assert.False(t, ok)

	synctest.Test(t, func(t *testing.T) {
		s := newServer(nil, nil, "", hooks{})
		cli := serve(s, time.Now())
		defer cli.Close()

		err := exchange(cli, "bogus")

		require.ErrorIs(t, err, ErrRejected)
		assert.Contains(t, err.Error(), `"`+replyUnknown+`"`)
		assert.NotErrorIs(t, err, ErrBusy)
		assert.Empty(t, s.cmds)
	})
}

func TestFullQueueReportsBusy(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s := newServer(nil, nil, "", hooks{})
		for range queueSize {
			s.cmds <- domain.Press{Cmd: domain.CommandPress} // the consumer is stalled
		}
		cli := serve(s, time.Now())
		defer cli.Close()

		start := time.Now()
		err := exchange(cli, "command")

		assert.ErrorIs(t, err, ErrBusy)
		assert.Equal(t, pushTimeout, time.Since(start))
		assert.Len(t, s.cmds, queueSize)
	})
}

// A request line without its newline when the read deadline hits is never
// queued.
func TestPartialLineIsNotEnqueued(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s := newServer(nil, nil, "", hooks{})
		cli := serve(s, time.Now())
		defer cli.Close()
		go func() { _, _ = cli.Write([]byte("comma")) }()

		reply, err := readFrame(cli)

		require.NoError(t, err)
		assert.Equal(t, replyUnknown, reply)
		assert.Empty(t, s.cmds)
	})
}

func TestOversizeLineIsRejected(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s := newServer(nil, nil, "", hooks{})
		cli := serve(s, time.Now())
		defer cli.Close()
		go func() { _, _ = cli.Write([]byte(strings.Repeat("a", 3*maxFrame) + "\n")) }()

		reply, err := readFrame(cli)

		require.NoError(t, err)
		assert.Equal(t, replyUnknown, reply)
		assert.Empty(t, s.cmds)
	})
}

// A reply cut short is a transport error, not a rejection.
func TestClientReplyMustBeComplete(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		srv, cli := net.Pipe()
		defer cli.Close()
		go func() {
			_, _ = io.ReadFull(srv, make([]byte, len("command\n")))
			_, _ = srv.Write([]byte("o")) // "ok" without its newline
			srv.Close()
		}()

		err := exchange(cli, "command")

		require.Error(t, err)
		assert.ErrorIs(t, err, io.EOF)
		assert.NotErrorIs(t, err, ErrRejected)
		assert.NotErrorIs(t, err, ErrBusy)
	})
}

// A connection that waited so long in the queue that its client may have given
// up gets "busy" and is never delivered.
func TestExpiredPendingIsBusyAndNeverDelivered(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s := newServer(nil, nil, "", hooks{})
		srv, cli := net.Pipe()
		defer cli.Close()
		s.enqueue(srv)
		result := make(chan error, 1)
		go func() { result <- exchange(cli, "command") }()

		// The handler is busy elsewhere until the request is too old.
		time.Sleep(exchangeTimeout - pushTimeout + time.Millisecond)
		s.wg.Go(s.drain)
		synctest.Wait()

		assert.ErrorIs(t, <-result, ErrBusy)
		assert.Empty(t, s.cmds, "a press the client gave up on is never applied")
		require.NoError(t, s.Close())
	})
}

// Two connections accepted in order are delivered in that order, even when
// the second client is ready first.
func TestDeliveryFollowsAcceptOrder(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s := newServer(nil, nil, "", hooks{})
		s.wg.Go(s.drain)

		aSrv, aCli := net.Pipe()
		defer aCli.Close()
		s.enqueue(aSrv)
		time.Sleep(10 * time.Millisecond)
		bSrv, bCli := net.Pipe()
		defer bCli.Close()
		s.enqueue(bSrv)

		bDone := make(chan error, 1)
		go func() { bDone <- exchange(bCli, "cancel") }() // ready first
		synctest.Wait()
		select {
		case err := <-bDone:
			t.Fatalf("second connection completed before the first: %v", err)
		default:
		}
		time.Sleep(100 * time.Millisecond) // the first client is slower
		require.NoError(t, exchange(aCli, "command"))
		require.NoError(t, <-bDone)

		first, second := <-s.Commands(), <-s.Commands()
		assert.Equal(t, domain.CommandPress, first.Cmd)
		assert.Equal(t, domain.CommandCancel, second.Cmd)
		assert.True(t, first.At.Before(second.At))
		require.NoError(t, s.Close())
	})
}

// A press accepted while the handler is busy with a slow connection keeps its
// accept-time stamp.
func TestPressKeepsAcceptTimeWhileHandlerIsBlocked(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s := newServer(nil, nil, "", hooks{})
		s.wg.Go(s.drain)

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
		require.NoError(t, s.Close())
	})
}

// Close during a push that waits for room aborts it, joins the goroutines,
// and only then releases the lock.
func TestCloseAbortsPushAndJoinsBeforeUnlock(t *testing.T) {
	dir := t.TempDir()
	p := Paths{Lock: filepath.Join(dir, "l"), Socket: filepath.Join(dir, "s")}
	blocked := make(chan struct{})
	var lockHeldAtUnlock bool
	h := hooks{
		pushBlocked: func() { close(blocked) },
		beforeUnlock: func() {
			// The goroutines are joined; the lock must still be held.
			s2, ok, err := Listen(p)
			lockHeldAtUnlock = err == nil && !ok
			if s2 != nil {
				_ = s2.Close()
			}
		},
	}
	s, ok, err := listen(p, h)
	require.NoError(t, err)
	require.True(t, ok)
	for range queueSize {
		s.cmds <- domain.Press{Cmd: domain.CommandPress} // the consumer is stalled
	}
	sent := make(chan error, 1)
	go func() { sent <- Send(p, domain.CommandPress) }()
	<-blocked // the handler waits for room

	require.NoError(t, s.Close())

	assert.True(t, lockHeldAtUnlock, "lock released before the goroutines were joined")
	err = <-sent
	require.Error(t, err, "the press must not be acknowledged")
	assert.NotErrorIs(t, err, ErrBusy)
	assert.Len(t, s.cmds, queueSize, "the aborted push delivered nothing")
	s2, ok, err := Listen(p)
	require.NoError(t, err)
	assert.True(t, ok, "lock is free once Close returned")
	require.NoError(t, s2.Close())
}

// A press applied right at the server's age limit, after waiting for room in
// the queue, is still acknowledged: the client's deadline started before the
// accept (200 ms, under clientMargin) and has a margin for the push and reply.
func TestPressJustUnderTheLimitIsAppliedAndAcknowledged(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s := newServer(nil, nil, "", hooks{})
		for range queueSize {
			s.cmds <- domain.Press{Cmd: domain.CommandToggle} // the consumer is stalled
		}
		srv, cli := net.Pipe()
		defer cli.Close()
		clientStart := time.Now()
		result := make(chan error, 1)
		go func() { result <- exchange(cli, "command") }()

		time.Sleep(200 * time.Millisecond) // the accept delay, under clientMargin
		s.enqueue(srv)
		time.Sleep(exchangeTimeout - pushTimeout) // the request is at the limit
		s.wg.Go(s.drain)
		synctest.Wait() // the push waits for room
		time.Sleep(pushTimeout - time.Millisecond)
		<-s.cmds // room, just before the push gives up
		synctest.Wait()

		require.NoError(t, <-result, "the client must still be waiting")
		// The client has waited over exchangeTimeout: a deadline without the
		// margin would have expired before this reply.
		assert.Greater(t, time.Since(clientStart), exchangeTimeout)
		assert.Less(t, time.Since(clientStart), clientTimeout)
		var last domain.Press
		for len(s.cmds) > 0 {
			last = <-s.cmds
		}
		assert.Equal(t, domain.CommandPress, last.Cmd, "the press was queued")
		require.NoError(t, s.Close())
	})
}

// With pending full, the busy reply is written by a goroutine Close joins.
func TestCloseJoinsBusyWriter(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s := newServer(nil, nil, "", hooks{})
		for range queueSize { // no drain: pending stays full
			srv, cli := net.Pipe()
			defer cli.Close()
			s.enqueue(srv)
		}
		srv, cli := net.Pipe()
		defer cli.Close()
		s.enqueue(srv) // over the limit: a busy writer starts, nobody reads
		synctest.Wait()

		start := time.Now()
		require.NoError(t, s.Close())

		// Close waited for the writer, which gave up at its write deadline.
		assert.Equal(t, time.Second, time.Since(start))
		_, err := cli.Read(make([]byte, 1))
		assert.ErrorIs(t, err, io.EOF)
	})
}
