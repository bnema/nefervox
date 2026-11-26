package anthropic

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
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
				defer c.CloseNow()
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
			text, err := (&Transcriber{Credentials: credentials{}, URL: srv.URL}).Transcribe(ctx, domain.Audio{Data: wav}, lang)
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
				defer c.CloseNow()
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
			_, err := (&Transcriber{Credentials: credentials{}, URL: srv.URL}).Transcribe(context.Background(), domain.Audio{Data: recorder.WAV([]byte{0, 0})}, "")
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
			_, err := (&Transcriber{Credentials: credentials{}, URL: srv.URL}).Transcribe(context.Background(), domain.Audio{Data: recorder.WAV([]byte{0, 0})}, "")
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
		defer c.CloseNow()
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
	_, err := (&Transcriber{Credentials: credentials{}, URL: srv.URL}).Transcribe(ctx, domain.Audio{Data: recorder.WAV([]byte{0, 0})}, "")
	assert.ErrorIs(t, err, context.Canceled)
}

func TestFinalizeTimeoutAndKeepAlive(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		c, err := websocket.Accept(w, r, nil)
		if !assert.NoError(t, err) {
			return
		}
		defer c.CloseNow()
		closed := false
		for {
			_, b, err := c.Read(r.Context())
			if err != nil {
				return
			}
			var event struct{ Type string }
			_ = json.Unmarshal(b, &event)
			if event.Type == "CloseStream" {
				closed = true
				_ = c.Write(r.Context(), websocket.MessageText, []byte(`{"type":"TranscriptEndpoint"}`))
			}
			if closed && event.Type == "KeepAlive" {
				returnAfterRead(c, r.Context())
				return
			}
		}
	}))
	defer srv.Close()
	start := time.Now()
	_, err := (&Transcriber{Credentials: credentials{}, URL: srv.URL}).Transcribe(context.Background(), domain.Audio{Data: recorder.WAV([]byte{0, 0})}, "")
	assert.ErrorContains(t, err, "timed out")
	assert.GreaterOrEqual(t, time.Since(start), 10*time.Second)
}

func returnAfterRead(c *websocket.Conn, ctx context.Context) { _, _, _ = c.Read(ctx) }
