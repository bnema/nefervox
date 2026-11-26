package anthropic

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"testing"
	"time"

	"bnema.dev/nefervox/internal/adapters/recorder"
	"bnema.dev/nefervox/internal/domain"
	"github.com/coder/websocket"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type credentials struct{}

func (credentials) Credential(context.Context) (domain.Credential, error) {
	return domain.Credential{AccessToken: "tok"}, nil
}

func TestTranscribe(t *testing.T) {
	for _, lang := range []string{"fr", ""} {
		t.Run("language="+lang, func(t *testing.T) {
			pcm := bytes.Repeat([]byte{1, 2}, 4001)
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				assert.Equal(t, "Bearer tok", r.Header.Get("Authorization"))
				assert.Equal(t, "cli", r.Header.Get("x-app"))
				expected := url.Values{"encoding": {"linear16"}, "sample_rate": {"16000"}, "channels": {"1"}, "endpointing_ms": {"300"}, "utterance_end_ms": {"1000"}, "use_conversation_engine": {"true"}}
				if lang != "" {
					expected.Set("language", lang)
				}
				assert.Equal(t, expected, r.URL.Query())
				c, err := websocket.Accept(w, r, nil)
				if !assert.NoError(t, err) {
					return
				}
				defer func() { _ = c.CloseNow() }() // best-effort teardown; the peer may have closed first
				ctx, cancel := context.WithTimeout(r.Context(), 3*time.Second)
				defer cancel()
				typ, b, err := c.Read(ctx)
				if !assert.NoError(t, err) {
					return
				}
				assert.Equal(t, websocket.MessageText, typ)
				assert.JSONEq(t, `{"type":"KeepAlive"}`, string(b))
				var received []byte
				for {
					typ, b, err = c.Read(ctx)
					if !assert.NoError(t, err) {
						return
					}
					if typ == websocket.MessageText {
						assert.JSONEq(t, `{"type":"CloseStream"}`, string(b))
						break
					}
					assert.LessOrEqual(t, len(b), 3200)
					received = append(received, b...)
				}
				assert.Equal(t, pcm, received)
				for _, event := range []string{`{"type":"TranscriptText","data":"Bon"}`, `{"type":"TranscriptText","data":" Bonjour "}`, `{"type":"TranscriptEndpoint"}`, `{"type":"TranscriptInterim","data":"le"}`, `{"type":"TranscriptText","data":" monde. "}`} {
					if !assert.NoError(t, c.Write(ctx, websocket.MessageText, []byte(event))) {
						return
					}
				}
				_ = c.Close(websocket.StatusNormalClosure, "")
			}))
			defer srv.Close()
			// Odd-sized metadata chunk and padding before fmt/data: not a 44-byte header.
			wav := recorder.WAV(pcm)
			wav = append(append(append([]byte{}, wav[:12]...), []byte{'J', 'U', 'N', 'K', 1, 0, 0, 0, 42, 0}...), wav[12:]...)
			binary.LittleEndian.PutUint32(wav[4:8], uint32(len(wav)-8))
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			text, err := (&Transcriber{Credentials: credentials{}, URL: srv.URL, Quiet: time.Millisecond * 20}).Transcribe(ctx, domain.Audio{Data: wav}, lang)
			require.NoError(t, err)
			assert.Equal(t, "Bonjour monde.", text)
		})
	}
}

func TestServerErrors(t *testing.T) {
	for _, kind := range []string{"TranscriptError", "error"} {
		t.Run(kind, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				c, err := websocket.Accept(w, r, nil)
				if !assert.NoError(t, err) {
					return
				}
				defer func() { _ = c.CloseNow() }() // best-effort teardown; the peer may have closed first
				for {
					_, b, err := c.Read(r.Context())
					if err != nil {
						return
					}
					var msg struct{ Type string }
					_ = json.Unmarshal(b, &msg)
					if msg.Type == "CloseStream" {
						break
					}
				}
				_ = c.Write(r.Context(), websocket.MessageText, []byte(`{"type":"`+kind+`","description":"secret","message":"secret"}`))
				// Wait for the client to release the connection.
				_, _, _ = c.Read(r.Context())
			}))
			defer srv.Close()
			_, err := (&Transcriber{Credentials: credentials{}, URL: srv.URL, Quiet: time.Millisecond * 20}).Transcribe(context.Background(), domain.Audio{Data: recorder.WAV([]byte{0, 0})}, "")
			assert.ErrorContains(t, err, "transcription failed")
			assert.NotContains(t, err.Error(), "secret")
		})
	}
}

func TestUpgradeRejected(t *testing.T) {
	for _, status := range []int{401, 403, 500} {
		t.Run(http.StatusText(status), func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(status) }))
			defer srv.Close()
			_, err := (&Transcriber{Credentials: credentials{}, URL: srv.URL, Quiet: time.Millisecond * 20}).Transcribe(context.Background(), domain.Audio{Data: recorder.WAV([]byte{0, 0})}, "")
			assert.ErrorContains(t, err, strconv.Itoa(status))
			if status != 500 {
				assert.ErrorIs(t, err, domain.ErrUnauthorized)
				assert.ErrorContains(t, err, "nefervox login anthropic")
			} else {
				assert.ErrorContains(t, err, "500")
			}
		})
	}
}

func TestBadWAV(t *testing.T) {
	for _, offset := range []int{20, 22, 24, 34, 40} {
		wav := recorder.WAV([]byte{0, 0})
		wav[offset] = 99
		_, err := (&Transcriber{}).Transcribe(context.Background(), domain.Audio{Data: wav}, "")
		assert.ErrorContains(t, err, "PCM format 1, 16-bit, mono, 16000 Hz")
	}
	for _, b := range [][]byte{nil, []byte("raw PCM"), recorder.WAV(nil), recorder.WAV([]byte{1})} {
		_, err := wavPCM(b)
		assert.Error(t, err)
	}
}

func TestContextCancel(t *testing.T) {
	ready := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		c, err := websocket.Accept(w, r, nil)
		if !assert.NoError(t, err) {
			return
		}
		defer func() { _ = c.CloseNow() }() // best-effort teardown; the peer may have closed first
		close(ready)
		for {
			if _, _, err := c.Read(r.Context()); err != nil {
				return
			}
		}
	}))
	defer srv.Close()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go func() { <-ready; cancel() }()
	_, err := (&Transcriber{Credentials: credentials{}, URL: srv.URL, Quiet: time.Millisecond * 20}).Transcribe(ctx, domain.Audio{Data: recorder.WAV([]byte{0, 0})}, "")
	assert.ErrorIs(t, err, context.Canceled)
}

func TestReaderFailureInterruptsUpload(t *testing.T) {
	for _, event := range []string{`{"type":"TranscriptError"}`, `{malformed`} {
		t.Run(event, func(t *testing.T) {
			release := make(chan struct{})
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				c, err := websocket.Accept(w, r, nil)
				if !assert.NoError(t, err) {
					return
				}
				defer func() { _ = c.CloseNow() }() // best-effort teardown; the peer may have closed first
				_ = c.Write(r.Context(), websocket.MessageText, []byte(event))
				<-release // deliberately never read the upload
			}))
			defer srv.Close()
			defer close(release)
			done := make(chan error, 1)
			go func() {
				_, err := (&Transcriber{Credentials: credentials{}, URL: srv.URL}).Transcribe(context.Background(), domain.Audio{Data: recorder.WAV(make([]byte, 16<<20))}, "")
				done <- err
			}()
			select {
			case err := <-done:
				assert.Error(t, err)
			case <-time.After(2 * time.Second):
				t.Fatal("upload stuck after reader failure")
			}
		})
	}
}

type racingConn struct {
	target     string
	trigger    chan struct{}
	readStep   int
	keepalives int
}

func (c *racingConn) Read(ctx context.Context) (websocket.MessageType, []byte, error) {
	if c.readStep == 0 {
		c.readStep++
		return websocket.MessageText, []byte(`{"type":"TranscriptText","data":"complete"}`), nil
	}
	select {
	case <-c.trigger:
		return 0, nil, websocket.CloseError{Code: websocket.StatusNormalClosure}
	case <-ctx.Done():
		return 0, nil, ctx.Err()
	}
}
func (c *racingConn) Write(ctx context.Context, _ websocket.MessageType, b []byte) error {
	var msg struct{ Type string }
	_ = json.Unmarshal(b, &msg)
	if msg.Type == "KeepAlive" {
		c.keepalives++
		if c.keepalives == 1 {
			return nil
		}
	}
	if msg.Type == c.target {
		close(c.trigger)
		<-ctx.Done()
		return ctx.Err()
	}
	return nil
}
func (c *racingConn) CloseNow() error { return nil }

func TestNormalCloseWinsWriteFailure(t *testing.T) {
	for _, target := range []string{"CloseStream", "KeepAlive"} {
		t.Run(target, func(t *testing.T) {
			c := &racingConn{target: target, trigger: make(chan struct{})}
			clk := newManualClock()
			clk.onFinal = func() { clk.tick() }
			text, err := (&Transcriber{clock: clk}).run(context.Background(), c, bytes.NewReader(nil), nil, 0)
			require.NoError(t, err)
			assert.Equal(t, "complete", text)
		})
	}
}

func TestStreamUpdates(t *testing.T) {
	for _, kinds := range [][]string{{"TranscriptInterim", "TranscriptInterim"}, {"TranscriptText", "TranscriptText"}, {"TranscriptInterim", "TranscriptText"}} {
		t.Run(strings.Join(kinds, "/"), func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				assert.False(t, r.URL.Query().Has("forward_interims"))
				c, err := websocket.Accept(w, r, nil)
				if !assert.NoError(t, err) {
					return
				}
				defer func() { _ = c.CloseNow() }() // best-effort teardown; the peer may have closed first
				for {
					_, b, err := c.Read(r.Context())
					if err != nil {
						return
					}
					if strings.Contains(string(b), "CloseStream") {
						break
					}
				}
				for _, msg := range []string{
					`{"type":"` + kinds[0] + `","data":"one"}`,
					`{"type":"` + kinds[1] + `","data":"one"}`,
					`{"type":"TranscriptEndpoint"}`,
					`{"type":"` + kinds[0] + `","data":"two"}`,
					`{"type":"` + kinds[1] + `","data":"two three"}`,
				} {
					if !assert.NoError(t, c.Write(r.Context(), websocket.MessageText, []byte(msg))) {
						return
					}
				}
				_ = c.Close(websocket.StatusNormalClosure, "")
			}))
			defer srv.Close()
			var updates []string
			text, err := (&Transcriber{Credentials: credentials{}, URL: srv.URL}).Stream(context.Background(), bytes.NewReader([]byte{0, 0}), "", func(s string) { updates = append(updates, s) })
			require.NoError(t, err)
			assert.Equal(t, []string{"one", "one two", "one two three"}, updates)
			assert.Equal(t, "one two three", text)
			for _, s := range updates[1:] {
				assert.True(t, strings.HasPrefix(s, updates[0]))
			}
		})
	}
}

func TestLivePCM(t *testing.T) {
	reader, writer := io.Pipe()
	defer func() { _ = reader.Close() }() // io.Pipe Close never fails
	defer func() { _ = writer.Close() }()
	received := make(chan []byte, 2)
	closed := make(chan time.Time, 1)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		c, err := websocket.Accept(w, r, nil)
		if !assert.NoError(t, err) {
			return
		}
		defer func() { _ = c.CloseNow() }() // best-effort teardown; the peer may have closed first
		for {
			typ, b, err := c.Read(r.Context())
			if err != nil {
				return
			}
			if typ == websocket.MessageBinary {
				received <- b
			}
			if strings.Contains(string(b), "CloseStream") {
				closed <- time.Now()
				_ = c.Close(websocket.StatusNormalClosure, "")
				return
			}
		}
	}))
	defer srv.Close()
	done := make(chan error, 1)
	go func() {
		_, err := (&Transcriber{Credentials: credentials{}, URL: srv.URL}).Stream(context.Background(), reader, "", nil)
		done <- err
	}()
	for _, part := range [][]byte{{1, 2}, {3, 4, 5, 6}} {
		_, err := writer.Write(part)
		require.NoError(t, err)
		select {
		case got := <-received:
			assert.Equal(t, part, got)
		case <-time.After(time.Second):
			t.Fatal("audio not sent")
		}
		select {
		case <-closed:
			t.Fatal("CloseStream before EOF")
		default:
		}
	}
	require.NoError(t, writer.Close())
	select {
	case at := <-closed:
		_ = at
	case <-time.After(time.Second):
		t.Fatal("CloseStream delayed after EOF")
	}
	require.NoError(t, <-done)
}

func TestStreamCancelBlockedPCM(t *testing.T) {
	entered := make(chan struct{})
	reader, writer := io.Pipe()
	defer func() { _ = reader.Close() }() // io.Pipe Close never fails
	defer func() { _ = writer.Close() }()
	ready := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		c, err := websocket.Accept(w, r, nil)
		if !assert.NoError(t, err) {
			return
		}
		defer func() { _ = c.CloseNow() }() // best-effort teardown; the peer may have closed first
		close(ready)
		for {
			if _, _, err := c.Read(r.Context()); err != nil {
				return
			}
		}
	}))
	defer srv.Close()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	go func() {
		_, err := (&Transcriber{Credentials: credentials{}, URL: srv.URL}).Stream(ctx, &enteredReader{Reader: reader, entered: entered}, "", nil)
		done <- err
	}()
	<-ready
	<-entered
	cancel()
	select {
	case err := <-done:
		assert.ErrorIs(t, err, context.Canceled)
	case <-time.After(time.Second):
		t.Fatal("cancel blocked on PCM")
	}
}
