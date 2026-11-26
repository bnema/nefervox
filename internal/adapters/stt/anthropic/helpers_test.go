package anthropic

import (
	"bytes"
	"context"
	"net"
	"net/http"
	"sync"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/stretchr/testify/mock"

	"bnema.dev/nefervox/internal/domain"
	anthropicmocks "bnema.dev/nefervox/internal/mocks/anthropic"
	portsmocks "bnema.dev/nefervox/internal/mocks/ports"
)

// credentials returns a CredentialSource mock yielding the token "tok" once.
func credentials(t *testing.T) *portsmocks.MockCredentialSource {
	m := portsmocks.NewMockCredentialSource(t)
	m.EXPECT().Credential(mock.Anything).Return(domain.Credential{AccessToken: "tok"}, nil).Once()
	return m
}

// pipeListener feeds net.Pipe server ends to an http.Server. Unlike loopback
// sockets, net.Pipe blocks durably, so the WebSocket server and client run
// inside a synctest bubble on its fake clock.
type pipeListener struct {
	conns  chan net.Conn
	closed chan struct{}
	once   sync.Once
}

func (l *pipeListener) Accept() (net.Conn, error) {
	select {
	case c := <-l.conns:
		return c, nil
	case <-l.closed:
		return nil, net.ErrClosed
	}
}
func (l *pipeListener) Close() error   { l.once.Do(func() { close(l.closed) }); return nil }
func (l *pipeListener) Addr() net.Addr { return &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1)} }

// pipeServer serves handler over in-memory connections and returns its URL and
// the client that dials it. Call it inside a synctest bubble; cleanup closes
// the server before the bubble ends.
func pipeServer(t *testing.T, handler http.Handler) (string, *http.Client) {
	l := &pipeListener{conns: make(chan net.Conn), closed: make(chan struct{})}
	srv := &http.Server{Handler: handler}
	served := make(chan struct{})
	go func() { defer close(served); _ = srv.Serve(l) }() // returns ErrServerClosed on cleanup
	tr := &http.Transport{DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
		client, server := net.Pipe()
		select {
		case l.conns <- server:
			return client, nil
		case <-l.closed:
			return nil, net.ErrClosed
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}}
	t.Cleanup(func() {
		tr.CloseIdleConnections()
		_ = srv.Close() // in-memory connections; nothing to report
		<-served
	})
	return "http://voice.test/", &http.Client{Transport: tr}
}

const (
	keepAliveMsg   = `{"type":"KeepAlive"}`
	closeStreamMsg = `{"type":"CloseStream"}`
)

// connWrite is one message captured from a MockVoiceConn Write.
type connWrite struct {
	typ  websocket.MessageType
	data []byte
	at   time.Time
}

// newConn returns a MockVoiceConn that expects CloseNow: run always closes
// the connection, from the reader and on return.
func newConn(t *testing.T) *anthropicmocks.MockVoiceConn {
	m := anthropicmocks.NewMockVoiceConn(t)
	m.EXPECT().CloseNow().Return(nil)
	return m
}

// scriptReads queues server text messages, served in order once each.
func scriptReads(m *anthropicmocks.MockVoiceConn, msgs ...string) {
	for _, msg := range msgs {
		m.EXPECT().Read(mock.Anything).Return(websocket.MessageText, []byte(msg), nil).Once()
	}
}

// readsCloseNormally ends the read script with a normal close.
func readsCloseNormally(m *anthropicmocks.MockVoiceConn) {
	m.EXPECT().Read(mock.Anything).Return(0, nil, websocket.CloseError{Code: websocket.StatusNormalClosure})
}

// readsBlock ends the read script with a Read that waits for its context.
func readsBlock(m *anthropicmocks.MockVoiceConn) {
	m.EXPECT().Read(mock.Anything).RunAndReturn(func(ctx context.Context) (websocket.MessageType, []byte, error) {
		<-ctx.Done()
		return 0, nil, ctx.Err()
	})
}

// capture returns a Write Run func appending to the caller-owned writes.
func capture(mu *sync.Mutex, writes *[]connWrite) func(context.Context, websocket.MessageType, []byte) {
	return func(_ context.Context, typ websocket.MessageType, b []byte) {
		mu.Lock()
		defer mu.Unlock()
		*writes = append(*writes, connWrite{typ: typ, data: bytes.Clone(b), at: time.Now()})
	}
}

// writeKind names a captured write: KeepAlive, CloseStream or binary.
func writeKind(w connWrite) string {
	switch {
	case w.typ != websocket.MessageText:
		return "binary"
	case bytes.Contains(w.data, []byte("CloseStream")):
		return "CloseStream"
	default:
		return "KeepAlive"
	}
}

// offsets lists when each write of kind happened, relative to the first
// write. Call it after run returns.
func offsets(writes []connWrite, kind string) []time.Duration {
	var out []time.Duration
	for _, w := range writes {
		if writeKind(w) == kind {
			out = append(out, w.at.Sub(writes[0].at))
		}
	}
	return out
}

// firstSent returns when kind was first written, or ok false.
func firstSent(mu *sync.Mutex, writes *[]connWrite, kind string) (at time.Time, ok bool) {
	mu.Lock()
	defer mu.Unlock()
	for _, w := range *writes {
		if writeKind(w) == kind {
			return w.at, true
		}
	}
	return time.Time{}, false
}
