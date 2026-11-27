package chatgpt

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"

	"bnema.dev/nefervox/internal/domain"
	portsmocks "bnema.dev/nefervox/internal/mocks/ports"
)

// fakeRealtime is one server side of the Realtime WebSocket.
type fakeRealtime struct {
	t    *testing.T
	ctx  context.Context
	conn *websocket.Conn
}

func (f *fakeRealtime) send(v string) {
	assert.NoError(f.t, f.conn.Write(f.ctx, websocket.MessageText, []byte(v)))
}

// recv returns the next client event, or nil when the client went away.
func (f *fakeRealtime) recv() map[string]any {
	_, b, err := f.conn.Read(f.ctx)
	if err != nil {
		return nil
	}
	var ev map[string]any
	require.NoError(f.t, json.Unmarshal(b, &ev))
	return ev
}

// open answers the handshake and returns the session.update the client sent.
func (f *fakeRealtime) open() map[string]any {
	f.send(`{"type":"session.created"}`)
	ev := f.recv()
	f.send(`{"type":"session.updated"}`)
	return ev
}

// audio collects appended audio until commit and reports whether a commit arrived.
func (f *fakeRealtime) audio(onAppend func(n int)) ([]byte, bool) {
	var pcm []byte
	n := 0
	for {
		ev := f.recv()
		if ev == nil {
			return pcm, false
		}
		switch ev["type"] {
		case "input_audio_buffer.append":
			b, err := base64.StdEncoding.DecodeString(ev["audio"].(string))
			require.NoError(f.t, err)
			assert.Zero(f.t, len(b)%2, "appended audio keeps whole samples")
			pcm = append(pcm, b...)
			n++
			if onAppend != nil {
				onAppend(n)
			}
		case "input_audio_buffer.commit":
			return pcm, true
		default:
			f.t.Errorf("unexpected client event %v", ev["type"])
		}
	}
}

// serve starts a Realtime server running handler and returns a Transcriber for it.
func serve(t *testing.T, handler func(f *fakeRealtime)) *Transcriber {
	var wg sync.WaitGroup
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		assert.Equal(t, "Bearer tok", r.Header.Get("Authorization"))
		assert.Equal(t, "transcription", r.URL.Query().Get("intent"))
		c, err := websocket.Accept(w, r, nil)
		if !assert.NoError(t, err) {
			return
		}
		wg.Add(1)
		defer wg.Done()
		defer func() { _ = c.CloseNow() }()
		handler(&fakeRealtime{t: t, ctx: r.Context(), conn: c})
	}))
	t.Cleanup(func() { srv.Close(); wg.Wait() })
	creds := portsmocks.NewMockCredentialSource(t)
	creds.EXPECT().Credential(mock.Anything).Return(domain.Credential{AccessToken: "tok", AccountID: "acc"}, nil)
	return &Transcriber{Credentials: creds, RealtimeURL: "ws" + strings.TrimPrefix(srv.URL, "http") + "/v1/realtime?intent=transcription"}
}

func pcmOf(n int) []byte {
	b := make([]byte, n)
	for i := range b {
		b[i] = byte(i)
	}
	return b
}

// recorder collects update calls.
type recorder struct {
	mu    sync.Mutex
	texts []string
}

func (r *recorder) update(s string) { r.mu.Lock(); r.texts = append(r.texts, s); r.mu.Unlock() }
func (r *recorder) got() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]string{}, r.texts...)
}

func TestStreamSessionUpdate(t *testing.T) {
	for _, tc := range []struct {
		name, language string
		want           string
	}{
		{"language", "fr", `{"type":"session.update","session":{"type":"transcription","audio":{"input":{"format":{"type":"audio/pcm","rate":24000},"transcription":{"model":"gpt-live-transcribe","language":"fr"},"turn_detection":null}}}}`},
		{"auto-detect", "", `{"type":"session.update","session":{"type":"transcription","audio":{"input":{"format":{"type":"audio/pcm","rate":24000},"transcription":{"model":"gpt-live-transcribe"},"turn_detection":null}}}}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := make(chan string, 1)
			tr := serve(t, func(f *fakeRealtime) {
				f.send(`{"type":"session.created"}`)
				_, b, err := f.conn.Read(f.ctx)
				if assert.NoError(t, err) {
					got <- string(b)
				}
				f.send(`{"type":"error","error":{"code":"stop"}}`)
			})
			_, err := tr.Stream(context.Background(), bytes.NewReader(nil), tc.language, nil)
			require.Error(t, err)
			assert.JSONEq(t, tc.want, <-got)
		})
	}
}

func TestStream(t *testing.T) {
	input := pcmOf(3 * chunkBytes)
	tr := serve(t, func(f *fakeRealtime) {
		f.open()
		pcm, committed := f.audio(func(n int) {
			// Deltas arrive while audio is still being sent.
			switch n {
			case 1:
				f.send(`{"type":"conversation.item.input_audio_transcription.delta","item_id":"it1","delta":" Bonjour"}`)
			case 2:
				f.send(`{"type":"conversation.item.input_audio_transcription.delta","item_id":"it1","delta":","}`)
				f.send(`{"type":"some.unknown.event"}`)
			}
		})
		assert.True(t, committed)
		assert.Equal(t, input, pcm)
		f.send(`{"type":"input_audio_buffer.committed","item_id":"it1"}`)
		f.send(`{"type":"conversation.item.input_audio_transcription.delta","item_id":"it1","delta":" le monde"}`)
		f.send(`{"type":"conversation.item.input_audio_transcription.completed","item_id":"it1","transcript":" Bonjour, le monde."}`)
		f.recv() // wait for the client to close
	})
	var rec recorder
	text, err := tr.Stream(context.Background(), bytes.NewReader(input), "fr", rec.update)
	require.NoError(t, err)
	assert.Equal(t, "Bonjour, le monde.", text)
	assert.Equal(t, []string{"Bonjour", "Bonjour,", "Bonjour, le monde", "Bonjour, le monde."}, rec.got())
}

// chunked returns its chunks one Read at a time.
type chunked struct{ chunks [][]byte }

func (c *chunked) Read(p []byte) (int, error) {
	if len(c.chunks) == 0 {
		return 0, io.EOF
	}
	n := copy(p, c.chunks[0])
	c.chunks[0] = c.chunks[0][n:]
	if len(c.chunks[0]) == 0 {
		c.chunks = c.chunks[1:]
	}
	return n, nil
}

func TestStreamOddReads(t *testing.T) {
	input := pcmOf(2*chunkBytes + 2)
	tr := serve(t, func(f *fakeRealtime) {
		f.open()
		pcm, committed := f.audio(nil)
		assert.True(t, committed)
		assert.Equal(t, input, pcm)
		f.send(`{"type":"input_audio_buffer.committed","item_id":"a"}`)
		f.send(`{"type":"conversation.item.input_audio_transcription.completed","item_id":"a","transcript":"ok"}`)
		f.recv()
	})
	r := &chunked{chunks: [][]byte{input[:3], input[3 : chunkBytes+1], input[chunkBytes+1:]}}
	text, err := tr.Stream(context.Background(), r, "", nil)
	require.NoError(t, err)
	assert.Equal(t, "ok", text)
}

func TestStreamEmptyAudio(t *testing.T) {
	for _, n := range []int{0, chunkBytes - 2} {
		committed := make(chan bool, 1)
		tr := serve(t, func(f *fakeRealtime) {
			f.open()
			_, c := f.audio(nil)
			committed <- c
		})
		text, err := tr.Stream(context.Background(), bytes.NewReader(pcmOf(n)), "", nil)
		require.NoError(t, err)
		assert.Empty(t, text)
		assert.False(t, <-committed, "audio under 100 ms is not committed")
	}
}

func TestStreamFailures(t *testing.T) {
	afterCommit := func(events ...string) func(f *fakeRealtime) {
		return func(f *fakeRealtime) {
			f.open()
			f.audio(nil)
			for _, e := range events {
				f.send(e)
			}
			f.recv()
		}
	}
	for _, tc := range []struct {
		name    string
		handler func(f *fakeRealtime)
		want    string
	}{
		{"error at session", func(f *fakeRealtime) {
			f.send(`{"type":"session.created"}`)
			f.recv()
			f.send(`{"type":"error","error":{"code":"invalid_value","message":"rate too low"}}`)
			f.recv()
		}, "invalid_value"},
		{"error after commit", afterCommit(`{"type":"error","error":{"message":"boom"}}`), "(error)"},
		{"failed", afterCommit(
			`{"type":"input_audio_buffer.committed","item_id":"x"}`,
			`{"type":"conversation.item.input_audio_transcription.failed","item_id":"x","error":{"code":"server_error"}}`,
		), "server_error"},
		{"close before completion", func(f *fakeRealtime) {
			f.open()
			f.audio(nil)
			f.send(`{"type":"input_audio_buffer.committed","item_id":"x"}`)
			_ = f.conn.Close(websocket.StatusNormalClosure, "")
		}, "closed"},
		{"close during audio", func(f *fakeRealtime) {
			f.open()
			f.recv()
			_ = f.conn.Close(websocket.StatusNormalClosure, "")
		}, "closed"},
		{"invalid message", afterCommit(`not json`), "invalid"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tr := serve(t, tc.handler)
			_, err := tr.Stream(context.Background(), bytes.NewReader(pcmOf(2*chunkBytes)), "", nil)
			require.Error(t, err)
			assert.Contains(t, err.Error(), tc.want)
			assert.NotContains(t, err.Error(), "boom", "server messages stay out of errors")
		})
	}
}

func TestStreamUnauthorized(t *testing.T) {
	for _, code := range []int{401, 403} {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(code) }))
		creds := portsmocks.NewMockCredentialSource(t)
		creds.EXPECT().Credential(mock.Anything).Return(domain.Credential{AccessToken: "tok"}, nil)
		tr := &Transcriber{Credentials: creds, RealtimeURL: "ws" + strings.TrimPrefix(srv.URL, "http")}
		_, err := tr.Stream(context.Background(), bytes.NewReader(nil), "", nil)
		srv.Close()
		require.ErrorIs(t, err, domain.ErrUnauthorized)
		assert.Contains(t, err.Error(), "nefervox login chatgpt")
	}
}

func TestStreamCancel(t *testing.T) {
	for _, tc := range []struct {
		name string
		// eof ends the audio so the client waits for the transcript.
		eof bool
	}{{"during audio", false}, {"awaiting transcript", true}} {
		t.Run(tc.name, func(t *testing.T) {
			appended := make(chan struct{}, 1)
			tr := serve(t, func(f *fakeRealtime) {
				f.open()
				f.audio(func(int) {
					select {
					case appended <- struct{}{}:
					default:
					}
				})
				f.recv()
			})
			pr, pw := io.Pipe()
			t.Cleanup(func() { _ = pw.Close() })
			go func() {
				_, _ = pw.Write(pcmOf(2 * chunkBytes))
				if tc.eof {
					_ = pw.Close()
				}
			}()
			ctx, cancel := context.WithCancel(context.Background())
			errs := make(chan error, 1)
			go func() {
				_, err := tr.Stream(ctx, pr, "", nil)
				errs <- err
			}()
			<-appended
			cancel()
			select {
			case err := <-errs:
				assert.ErrorIs(t, err, context.Canceled)
			case <-time.After(2 * time.Second):
				t.Fatal("Stream did not return after cancellation")
			}
		})
	}
}
