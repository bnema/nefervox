package chatgpt

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/coder/websocket"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"

	"bnema.dev/nefervox/internal/domain"
	chatgptmocks "bnema.dev/nefervox/internal/mocks/chatgpt"
	portsmocks "bnema.dev/nefervox/internal/mocks/ports"
)

// realtimePeer uses a real WebSocket peer to exercise the handshake and wire protocol.
type realtimePeer struct {
	t    *testing.T
	ctx  context.Context
	conn *websocket.Conn
}

func (f *realtimePeer) send(v string) {
	assert.NoError(f.t, f.conn.Write(f.ctx, websocket.MessageText, []byte(v)))
}

// recv returns the next client event, or nil when the client went away.
func (f *realtimePeer) recv() map[string]any {
	_, b, err := f.conn.Read(f.ctx)
	if err != nil {
		if !errors.Is(err, io.EOF) && !errors.Is(err, net.ErrClosed) && websocket.CloseStatus(err) != websocket.StatusNormalClosure {
			f.t.Errorf("reading client event: %v", err)
		}
		return nil
	}
	var ev map[string]any
	if !assert.NoError(f.t, json.Unmarshal(b, &ev)) {
		return nil
	}
	return ev
}

// open answers the handshake and returns the session.update the client sent.
func (f *realtimePeer) open() map[string]any {
	f.send(`{"type":"session.created"}`)
	ev := f.recv()
	f.send(`{"type":"session.updated"}`)
	return ev
}

// audio collects appended audio until commit and reports whether a commit arrived.
func (f *realtimePeer) audio(onAppend func(n int)) ([]byte, bool) {
	var pcm []byte
	n := 0
	for {
		ev := f.recv()
		if ev == nil {
			return pcm, false
		}
		switch ev["type"] {
		case "input_audio_buffer.append":
			encoded, ok := ev["audio"].(string)
			if !assert.True(f.t, ok, "append missing audio") {
				return pcm, false
			}
			b, err := base64.StdEncoding.DecodeString(encoded)
			if !assert.NoError(f.t, err) {
				return pcm, false
			}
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
			return pcm, false
		}
	}
}

// serve starts a Realtime server running handler and returns a Transcriber for it.
func serve(t *testing.T, handler func(f *realtimePeer)) *Transcriber {
	var wg sync.WaitGroup
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		wg.Add(1)
		defer wg.Done()
		assert.Equal(t, "Bearer tok", r.Header.Get("Authorization"))
		assert.Equal(t, "transcription", r.URL.Query().Get("intent"))
		c, err := websocket.Accept(w, r, nil)
		if !assert.NoError(t, err) {
			return
		}
		defer func() { _ = c.CloseNow() }()
		ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
		defer cancel()
		handler(&realtimePeer{t: t, ctx: ctx, conn: c})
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

func streamTestContext(t *testing.T) context.Context {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	t.Cleanup(cancel)
	return ctx
}

// The integration tests use real loopback sockets, which cannot run inside a
// synctest bubble. Bound the channel handshakes instead.
func await[T any](t *testing.T, ch <-chan T) T {
	t.Helper()
	select {
	case v := <-ch:
		return v
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for test handshake")
		var zero T
		return zero
	}
}

type readFunc func([]byte) (int, error)

func (f readFunc) Read(p []byte) (int, error) { return f(p) }

type streamResult struct {
	text string
	err  error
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
			tr := serve(t, func(f *realtimePeer) {
				defer close(got)
				f.send(`{"type":"session.created"}`)
				_, b, err := f.conn.Read(f.ctx)
				if assert.NoError(t, err) {
					got <- string(b)
				}
				f.send(`{"type":"error","error":{"code":"stop"}}`)
			})
			_, err := tr.Stream(streamTestContext(t), bytes.NewReader(nil), tc.language, nil)
			require.Error(t, err)
			assert.JSONEq(t, tc.want, await(t, got))
		})
	}
}

func TestStream(t *testing.T) {
	input := pcmOf(chunkBytes)
	ctx := streamTestContext(t)
	pr, pw := io.Pipe()
	defer func() { _ = pr.Close() }()
	defer func() { _ = pw.Close() }()
	tr := serve(t, func(f *realtimePeer) {
		ev := f.recv()
		if !assert.Equal(t, "session.update", ev["type"]) {
			return
		}
		f.send(`{"type":"session.updated"}`)
		pcm, committed := f.audio(func(n int) {
			if n != 1 {
				return
			}
			f.send(`{"type":"conversation.item.input_audio_transcription.delta","item_id":"provisional","delta":" Draft"}`)
			f.send(`{"type":"conversation.item.input_audio_transcription.delta","item_id":"it1","delta":" Bonjour"}`)
			f.send(`{"type":"conversation.item.input_audio_transcription.failed","item_id":"unrelated","error":{"code":"server_error"}}`)
			f.send(`{"type":"conversation.item.input_audio_transcription.delta","item_id":"provisional","delta":" text"}`)
		})
		if !assert.True(t, committed) {
			return
		}
		assert.Equal(t, input, pcm)
		f.send(`{"type":"input_audio_buffer.committed","item_id":"it1"}`)
		f.send(`{"type":"conversation.item.input_audio_transcription.completed","item_id":"unrelated","transcript":"also wrong"}`)
		f.send(`{"type":"conversation.item.input_audio_transcription.delta","item_id":"it1","delta":", le monde"}`)
		f.send(`{"type":"conversation.item.input_audio_transcription.completed","item_id":"it1","transcript":" Bonjour, le monde."}`)
	})
	updates := make(chan string, 8)
	result := make(chan streamResult, 1)
	go func() {
		text, err := tr.Stream(ctx, pr, "fr", func(s string) {
			select {
			case updates <- s:
			default:
				t.Error("too many updates")
			}
		})
		result <- streamResult{text, err}
	}()
	written := make(chan error, 1)
	go func() { _, err := pw.Write(input); written <- err }()
	require.NoError(t, await(t, written))
	require.Equal(t, "Draft", await(t, updates))
	require.Equal(t, "Draft text", await(t, updates))
	require.NoError(t, pw.Close())
	got := await(t, result)
	require.NoError(t, got.err)
	assert.Equal(t, "Bonjour, le monde.", got.text)
	assert.Equal(t, "Bonjour", await(t, updates), "committed item replaces provisional snapshot")
	assert.Equal(t, "Bonjour, le monde", await(t, updates))
	assert.Equal(t, "Bonjour, le monde.", await(t, updates))
	assert.Empty(t, updates)
}

func TestStreamPCMReads(t *testing.T) {
	for _, tc := range []struct {
		name    string
		input   []byte
		source  func([]byte) io.Reader
		wantErr bool
	}{
		{"odd reads", pcmOf(2*chunkBytes + 2), func(b []byte) io.Reader {
			return io.MultiReader(bytes.NewReader(b[:3]), bytes.NewReader(b[3:chunkBytes+1]), bytes.NewReader(b[chunkBytes+1:]))
		}, false},
		{"exactly 100 ms with data and EOF", pcmOf(chunkBytes), func(b []byte) io.Reader {
			return readFunc(func(p []byte) (int, error) { return copy(p, b), io.EOF })
		}, false},
		{"read failure", nil, func([]byte) io.Reader {
			return readFunc(func([]byte) (int, error) { return 0, errors.New("source failed") })
		}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tr := serve(t, func(f *realtimePeer) {
				f.open()
				pcm, committed := f.audio(nil)
				assert.Equal(t, !tc.wantErr, committed)
				assert.Equal(t, tc.input, pcm)
				if committed {
					f.send(`{"type":"conversation.item.input_audio_transcription.completed","item_id":"a","transcript":"ok"}`)
					f.send(`{"type":"input_audio_buffer.committed","item_id":"a"}`)
				}
			})
			text, err := tr.Stream(streamTestContext(t), tc.source(tc.input), "", nil)
			if tc.wantErr {
				require.ErrorContains(t, err, "PCM read failed")
				return
			}
			require.NoError(t, err)
			assert.Equal(t, "ok", text)
		})
	}
}

func TestStreamEmptyAudio(t *testing.T) {
	for _, n := range []int{0, chunkBytes - 2} {
		committed := make(chan bool, 1)
		tr := serve(t, func(f *realtimePeer) {
			f.open()
			_, c := f.audio(nil)
			committed <- c
		})
		text, err := tr.Stream(streamTestContext(t), bytes.NewReader(pcmOf(n)), "", nil)
		require.NoError(t, err)
		assert.Empty(t, text)
		assert.False(t, await(t, committed), "audio under 100 ms is not committed")
	}
}

func TestStreamFailures(t *testing.T) {
	afterCommit := func(events ...string) func(f *realtimePeer) {
		return func(f *realtimePeer) {
			f.open()
			if _, committed := f.audio(nil); !assert.True(f.t, committed) {
				return
			}
			for _, e := range events {
				f.send(e)
			}
			assert.Nil(f.t, f.recv(), "expected client close after error")
		}
	}
	for _, tc := range []struct {
		name    string
		handler func(f *realtimePeer)
		want    string
	}{
		{"error at session", func(f *realtimePeer) {
			f.send(`{"type":"session.created"}`)
			f.recv()
			f.send(`{"type":"error","error":{"code":"invalid_request_error","message":"rate too low"}}`)
			f.recv()
		}, "invalid_request_error"},
		{"error after commit", afterCommit(`{"type":"error","error":{"message":"private transcript 123","code":"sk-sensitive-456"}}`), "(error)"},
		{"failed before acknowledgment", afterCommit(
			`{"type":"conversation.item.input_audio_transcription.failed","item_id":"x","error":{"code":"server_error"}}`,
			`{"type":"input_audio_buffer.committed","item_id":"x"}`,
		), "server_error"},
		{"close before completion", func(f *realtimePeer) {
			f.open()
			if _, committed := f.audio(nil); !assert.True(f.t, committed) {
				return
			}
			f.send(`{"type":"input_audio_buffer.committed","item_id":"x"}`)
			_ = f.conn.Close(websocket.StatusNormalClosure, "")
		}, "closed"},
		{"close during audio", func(f *realtimePeer) {
			f.open()
			f.recv()
			_ = f.conn.Close(websocket.StatusNormalClosure, "")
		}, "closed"},
		{"invalid message", afterCommit(`not json`), "invalid"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tr := serve(t, tc.handler)
			var pcm io.Reader = bytes.NewReader(pcmOf(2 * chunkBytes))
			if tc.name == "close during audio" {
				// Withhold EOF and other writes so this tests a read-side close.
				pr, pw := io.Pipe()
				defer func() { _ = pr.Close() }()
				defer func() { _ = pw.Close() }()
				pcm = io.MultiReader(bytes.NewReader(pcmOf(chunkBytes)), pr)
			}
			_, err := tr.Stream(streamTestContext(t), pcm, "", nil)
			require.Error(t, err)
			assert.Contains(t, err.Error(), tc.want)
			assert.NotContains(t, err.Error(), "private transcript 123")
			assert.NotContains(t, err.Error(), "sk-sensitive-456")
		})
	}
}

func TestStreamUnauthorized(t *testing.T) {
	for _, code := range []int{401, 403} {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(code) }))
		creds := portsmocks.NewMockCredentialSource(t)
		creds.EXPECT().Credential(mock.Anything).Return(domain.Credential{AccessToken: "tok"}, nil)
		tr := &Transcriber{Credentials: creds, RealtimeURL: "ws" + strings.TrimPrefix(srv.URL, "http")}
		_, err := tr.Stream(streamTestContext(t), bytes.NewReader(nil), "", nil)
		srv.Close()
		require.ErrorIs(t, err, domain.ErrUnauthorized)
		assert.Contains(t, err.Error(), "nefervox login chatgpt")
	}
}

func TestStreamCancelDuringAudio(t *testing.T) {
	tr := serve(t, func(f *realtimePeer) {
		f.open()
		_, committed := f.audio(nil)
		assert.False(t, committed)
	})
	pr, pw := io.Pipe()
	defer func() { _ = pr.Close() }()
	defer func() { _ = pw.Close() }()
	reading := make(chan struct{})
	src := readFunc(func(p []byte) (int, error) { close(reading); return pr.Read(p) })
	ctx, cancel := context.WithCancel(streamTestContext(t))
	defer cancel()
	errs := make(chan error, 1)
	go func() { _, err := tr.Stream(ctx, src, "", nil); errs <- err }()
	await(t, reading)
	cancel()
	require.ErrorIs(t, await(t, errs), context.Canceled)
}

func TestRealtimePCMWorkerExitsAfterPeerClose(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		events := make(chan string, 1)
		events <- `{"type":"session.updated"}`
		c := expectRealtimeReads(t, events)
		expectRealtimeWrite(c, "session.update").Return(nil)

		reading, release := make(chan struct{}), make(chan struct{})
		defer close(release)
		pcm := readFunc(func(p []byte) (int, error) {
			close(reading)
			<-release
			return copy(p, []byte{0, 0}), io.EOF
		})
		errs := make(chan error, 1)
		go func() { _, err := runRealtime(t.Context(), c, pcm, "", func(string) {}); errs <- err }()
		synctest.Wait()
		select {
		case <-reading:
		default:
			t.Fatal("PCM worker did not enter Read")
		}
		close(events)
		synctest.Wait()
		select {
		case err := <-errs:
			require.ErrorIs(t, err, errRealtimeClosed)
		default:
			t.Fatal("Stream did not return while PCM Read was blocked")
		}
		// Releasing Read on return leaves a chunk to hand off. The bubble fails
		// if the worker gets stuck trying to send it after the stream has exited.
	})
}

func TestRealtimeWaitsForSessionAndCancelsAfterCommit(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		events := make(chan string, 1)
		c := expectRealtimeReads(t, events)
		expectRealtimeWrite(c, "session.update").Return(nil)
		expectRealtimeWrite(c, "input_audio_buffer.append").Return(nil)
		committed := make(chan struct{})
		expectRealtimeWrite(c, "input_audio_buffer.commit").RunAndReturn(func(context.Context, websocket.MessageType, []byte) error {
			close(committed)
			return nil
		})
		var read bool
		input := bytes.NewReader(pcmOf(chunkBytes))
		pcm := readFunc(func(p []byte) (int, error) { read = true; return input.Read(p) })
		errs := make(chan error, 1)
		go func() { _, err := runRealtime(ctx, c, pcm, "", func(string) {}); errs <- err }()
		synctest.Wait()
		require.False(t, read, "PCM read before session.updated")
		events <- `{"type":"session.updated"}`
		synctest.Wait() // Write has returned and the stream is waiting for its transcript.
		require.True(t, read)
		require.Empty(t, errs)
		select {
		case <-committed:
		default:
			t.Fatal("commit not written")
		}
		cancel()
		synctest.Wait()
		select {
		case err := <-errs:
			require.ErrorIs(t, err, context.Canceled)
		default:
			t.Fatal("Stream did not return")
		}
	})
}

func expectRealtimeReads(t *testing.T, events <-chan string) *chatgptmocks.MockRealtimeConn {
	// Unexpected worker calls must panic, not call FailNow off the test goroutine.
	c := &chatgptmocks.MockRealtimeConn{}
	t.Cleanup(func() { c.AssertExpectations(t) })
	c.EXPECT().CloseNow().Return(nil).Twice()
	c.EXPECT().Read(mock.Anything).RunAndReturn(func(ctx context.Context) (websocket.MessageType, []byte, error) {
		select {
		case ev, ok := <-events:
			if !ok {
				return 0, nil, io.EOF
			}
			return websocket.MessageText, []byte(ev), nil
		case <-ctx.Done():
			return 0, nil, ctx.Err()
		}
	})
	return c
}

func expectRealtimeWrite(c *chatgptmocks.MockRealtimeConn, typ string) *chatgptmocks.MockRealtimeConn_Write_Call {
	call := c.EXPECT().Write(mock.Anything, websocket.MessageText, mock.MatchedBy(func(data []byte) bool {
		var ev realtimeEvent
		return json.Unmarshal(data, &ev) == nil && ev.Type == typ
	}))
	call.Once()
	return call
}

func TestRealtimeCommitWriteFailure(t *testing.T) {
	writeErr := errors.New("commit write failed")
	for _, mode := range []string{"matching final", "peer EOF", "reader canceled write", "reader blocked", "final during grace"} {
		t.Run(mode, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
				defer cancel()
				events := make(chan string, 3)
				c := expectRealtimeReads(t, events)
				expectRealtimeWrite(c, "session.update").RunAndReturn(func(context.Context, websocket.MessageType, []byte) error {
					events <- `{"type":"session.updated"}`
					return nil
				})
				expectRealtimeWrite(c, "input_audio_buffer.append").Return(nil)
				expectRealtimeWrite(c, "input_audio_buffer.commit").RunAndReturn(func(ctx context.Context, _ websocket.MessageType, _ []byte) error {
					switch mode {
					case "matching final":
						events <- `{"type":"input_audio_buffer.committed","item_id":"a"}`
						events <- `{"type":"conversation.item.input_audio_transcription.completed","item_id":"a","transcript":"ok"}`
						<-ctx.Done() // The reader has published the final and interrupted Write.
						return ctx.Err()
					case "peer EOF", "reader canceled write":
						close(events)
						if mode == "reader canceled write" {
							<-ctx.Done()
							return ctx.Err()
						}
					case "final during grace":
						go func() {
							time.Sleep(realtimeWriteGrace / 2) // Virtual time: Write has returned before this wakes.
							events <- `{"type":"input_audio_buffer.committed","item_id":"a"}`
							events <- `{"type":"conversation.item.input_audio_transcription.completed","item_id":"a","transcript":"ok"}`
						}()
					}
					return writeErr
				})
				text, err := runRealtime(ctx, c, bytes.NewReader(pcmOf(chunkBytes)), "", func(string) {})
				switch mode {
				case "matching final", "final during grace":
					require.NoError(t, err)
					assert.Equal(t, "ok", text)
				case "reader canceled write":
					require.ErrorIs(t, err, errRealtimeClosed)
					require.NotErrorIs(t, err, context.Canceled)
				default:
					require.ErrorIs(t, err, writeErr)
				}
			})
		})
	}
}

func TestRealtimeShortAudioTerminalResult(t *testing.T) {
	for _, mode := range []string{"server error", "caller canceled", "server error with PCM failure"} {
		t.Run(mode, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				parent, cancel := context.WithCancel(t.Context())
				defer cancel()
				events := make(chan string, 1)
				c := expectRealtimeReads(t, events)
				expectRealtimeWrite(c, "session.update").RunAndReturn(func(context.Context, websocket.MessageType, []byte) error {
					events <- `{"type":"session.updated"}`
					return nil
				})
				expectRealtimeWrite(c, "input_audio_buffer.append").RunAndReturn(func(ctx context.Context, _ websocket.MessageType, _ []byte) error {
					if mode == "caller canceled" {
						cancel()
					} else {
						events <- `{"type":"error","error":{"code":"server_error"}}`
					}
					// The write succeeds, but shutdown starts before upload observes
					// the EOF returned with this same chunk.
					<-ctx.Done()
					return nil
				})
				pcm := readFunc(func(p []byte) (int, error) {
					if mode == "server error with PCM failure" {
						return copy(p, []byte{0, 0}), errors.New("source failed")
					}
					return copy(p, []byte{0, 0}), io.EOF
				})
				_, err := runRealtime(parent, c, pcm, "", func(string) {})
				if mode == "caller canceled" {
					require.ErrorIs(t, err, context.Canceled)
				} else {
					require.ErrorContains(t, err, "server_error")
				}
			})
		})
	}
}

func TestRealtimePublishedFinalAtGraceBoundary(t *testing.T) {
	// Model the boundary with both channels ready: whichever the select
	// chooses, the already-published final must remain available to failWrite.
	done := make(chan struct{})
	close(done)
	grace := make(chan time.Time, 1)
	grace <- time.Time{}
	require.True(t, realtimeResultReady(t.Context(), done, grace))
}
