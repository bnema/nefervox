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

// connWrite is one message sent through a VoiceConn mock.
type connWrite struct {
	kind string // KeepAlive, CloseStream or binary
	at   time.Time
}

// connRecord is the state behind a MockVoiceConn. Read returns input as text
// messages and a normal close once input is closed. hook, when set, runs
// before a text write with its kind and per-kind count; its error fails the
// write.
type connRecord struct {
	input  chan string
	hook   func(ctx context.Context, kind string, n int) error
	mu     sync.Mutex
	writes []connWrite
	counts map[string]int
}

func (r *connRecord) read(ctx context.Context) (websocket.MessageType, []byte, error) {
	select {
	case s, ok := <-r.input:
		if !ok {
			return 0, nil, websocket.CloseError{Code: websocket.StatusNormalClosure}
		}
		return websocket.MessageText, []byte(s), nil
	case <-ctx.Done():
		return 0, nil, ctx.Err()
	}
}

func (r *connRecord) write(ctx context.Context, typ websocket.MessageType, b []byte) error {
	kind := "binary"
	if typ == websocket.MessageText {
		kind = "KeepAlive"
		if bytes.Contains(b, []byte("CloseStream")) {
			kind = "CloseStream"
		}
	}
	r.mu.Lock()
	r.writes = append(r.writes, connWrite{kind: kind, at: time.Now()})
	if r.counts == nil {
		r.counts = map[string]int{}
	}
	r.counts[kind]++
	n := r.counts[kind]
	r.mu.Unlock()
	if r.hook != nil && kind != "binary" {
		return r.hook(ctx, kind, n)
	}
	return nil
}

// sent returns when kind was first written, or ok false.
func (r *connRecord) sent(kind string) (at time.Time, ok bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, w := range r.writes {
		if w.kind == kind {
			return w.at, true
		}
	}
	return time.Time{}, false
}

// newConn returns a MockVoiceConn backed by r.
func newConn(t *testing.T, r *connRecord) *anthropicmocks.MockVoiceConn {
	m := anthropicmocks.NewMockVoiceConn(t)
	m.EXPECT().Read(mock.Anything).RunAndReturn(r.read).Maybe()
	m.EXPECT().Write(mock.Anything, mock.Anything, mock.Anything).RunAndReturn(r.write).Maybe()
	m.EXPECT().CloseNow().Return(nil).Maybe()
	return m
}
