package anthropic

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"sync"
	"testing"
	"testing/iotest"
	"testing/synctest"
	"time"

	"github.com/coder/websocket"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"

	"bnema.dev/nefervox/internal/adapters/recorder"
	"bnema.dev/nefervox/internal/domain"
)

// runResult is what a run goroutine reports to the test goroutine.
type runResult struct {
	text string
	err  error
	at   time.Time
}

func TestQuietBeforeCloseStream(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		c := newConn(t)
		// The test goroutine feeds server messages; closing input ends normally.
		input := make(chan string)
		c.EXPECT().Read(mock.Anything).RunAndReturn(func(ctx context.Context) (websocket.MessageType, []byte, error) {
			select {
			case s, ok := <-input:
				if !ok {
					return 0, nil, websocket.CloseError{Code: websocket.StatusNormalClosure}
				}
				return websocket.MessageText, []byte(s), nil
			case <-ctx.Done():
				return 0, nil, ctx.Err()
			}
		})
		var mu sync.Mutex
		var writes []connWrite
		c.EXPECT().Write(mock.Anything, websocket.MessageText, []byte(closeStreamMsg)).Run(capture(&mu, &writes)).Return(nil).Once()
		c.EXPECT().Write(mock.Anything, mock.Anything, mock.Anything).Run(capture(&mu, &writes)).Return(nil)
		done := make(chan runResult, 1)
		go func() {
			text, err := (&Transcriber{}).run(context.Background(), c, bytes.NewReader(nil), nil, 8*time.Second)
			done <- runResult{text, err, time.Now()}
		}()
		synctest.Wait() // upload finished: the quiet wait has started
		var last time.Time
		for _, text := range []string{"one", "one two", "one two three"} {
			input <- `{"type":"TranscriptText","data":"` + text + `"}`
			synctest.Wait()
			last = time.Now()
			// Each change restarts the 8s quiet interval: 4s later the timer
			// re-arms for the remaining 4s instead of finalizing.
			time.Sleep(4 * time.Second)
			synctest.Wait()
			_, sent := firstSent(&mu, &writes, "CloseStream")
			require.False(t, sent, "CloseStream before the transcript was quiet")
		}
		time.Sleep(4*time.Second - time.Nanosecond)
		synctest.Wait()
		_, sent := firstSent(&mu, &writes, "CloseStream")
		require.False(t, sent, "CloseStream before 8s of quiet")
		time.Sleep(time.Nanosecond)
		synctest.Wait()
		at, sent := firstSent(&mu, &writes, "CloseStream")
		require.True(t, sent, "CloseStream missing after 8s of quiet")
		assert.Equal(t, 8*time.Second, at.Sub(last))
		close(input)
		res := <-done
		require.NoError(t, res.err)
		// The 8s keepalive proves the ticker runs during the quiet wait; at 16s
		// the ticker and the quiet timer fire together, so either loop sends it.
		alive := offsets(writes, "KeepAlive")
		require.GreaterOrEqual(t, len(alive), 2, "keepalives at start and during the quiet wait")
		assert.Equal(t, []time.Duration{0, 8 * time.Second}, alive[:2], "keepalive during the quiet wait")
		assert.Len(t, offsets(writes, "CloseStream"), 1, "CloseStream sent once")
		assert.Equal(t, "one two three", res.text)
	})
}

func TestFinalizeDeadlineInterruptsKeepAlive(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var entered time.Time // written by run, read after done
		c := newConn(t)
		readsBlock(c)
		var mu sync.Mutex
		var writes []connWrite
		// The second KeepAlive, sent while waiting for the final transcript,
		// stalls until its context ends.
		c.EXPECT().Write(mock.Anything, websocket.MessageText, []byte(keepAliveMsg)).Return(nil).Once()
		c.EXPECT().Write(mock.Anything, websocket.MessageText, []byte(keepAliveMsg)).RunAndReturn(func(ctx context.Context, _ websocket.MessageType, _ []byte) error {
			entered = time.Now()
			<-ctx.Done()
			return ctx.Err()
		}).Once()
		c.EXPECT().Write(mock.Anything, mock.Anything, mock.Anything).Run(capture(&mu, &writes)).Return(nil)
		done := make(chan runResult, 1)
		go func() {
			_, err := (&Transcriber{}).run(context.Background(), c, bytes.NewReader(nil), nil, 0)
			done <- runResult{err: err, at: time.Now()}
		}()
		res := <-done
		closeAt, sent := firstSent(&mu, &writes, "CloseStream")
		require.True(t, sent)
		require.False(t, entered.IsZero(), "KeepAlive not sent while finalizing")
		assert.Less(t, entered.Sub(closeAt), 10*time.Second)
		assert.ErrorContains(t, res.err, "timed out")
		// The 10s final deadline interrupts the stalled KeepAlive.
		assert.Equal(t, 10*time.Second, res.at.Sub(closeAt))
	})
}

func TestTranscribeQuietDurationGate(t *testing.T) {
	for _, size := range []int{120 * domain.BytesPerSecond, 120*domain.BytesPerSecond + 2} {
		t.Run(time.Duration(size).String(), func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				var closedAt time.Time
				url, client := pipeServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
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
						if bytes.Contains(b, []byte("CloseStream")) {
							closedAt = time.Now()
							_ = c.Close(websocket.StatusNormalClosure, "")
							return
						}
					}
				}))
				start := time.Now()
				_, err := (&Transcriber{Credentials: credentials(t), URL: url, Client: client}).Transcribe(context.Background(), domain.Audio{Data: recorder.WAV(make([]byte, size))}, "")
				require.NoError(t, err)
				require.False(t, closedAt.IsZero(), "CloseStream missing")
				// In-memory upload takes no fake time: only the quiet wait shows.
				if size > 120*domain.BytesPerSecond {
					assert.Equal(t, 8*time.Second, closedAt.Sub(start))
				} else {
					assert.Zero(t, closedAt.Sub(start))
				}
			})
		})
	}
}

// A transcript that never settles still reaches CloseStream at the drain
// bound: max(30s, audio duration) after the upload.
func TestDrainBoundFinalizesChangingTranscript(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var closedAt time.Time
		url, client := pipeServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			c, err := websocket.Accept(w, r, nil)
			if !assert.NoError(t, err) {
				return
			}
			defer func() { _ = c.CloseNow() }() // best-effort teardown; the peer may have closed first
			ctx, cancel := context.WithCancel(r.Context())
			defer cancel()
			go func() {
				// A new interim every 5s keeps the 8s quiet wait from ending.
				tick := time.NewTicker(5 * time.Second)
				defer tick.Stop()
				for i := 0; ; i++ {
					select {
					case <-ctx.Done():
						return
					case <-tick.C:
					}
					if c.Write(ctx, websocket.MessageText, []byte(fmt.Sprintf(`{"type":"TranscriptText","data":"t%d"}`, i))) != nil {
						return
					}
				}
			}()
			for {
				_, b, err := c.Read(r.Context())
				if err != nil {
					return
				}
				if bytes.Contains(b, []byte("CloseStream")) {
					closedAt = time.Now()
					cancel()
					_ = c.Close(websocket.StatusNormalClosure, "")
					return
				}
			}
		}))
		start := time.Now()
		_, err := (&Transcriber{Credentials: credentials(t), URL: url, Client: client}).Transcribe(context.Background(), domain.Audio{Data: recorder.WAV(make([]byte, 121*domain.BytesPerSecond))}, "")
		require.NoError(t, err)
		require.False(t, closedAt.IsZero(), "CloseStream missing")
		assert.Equal(t, 121*time.Second, closedAt.Sub(start))
	})
}

func TestNormalCloseBeforeEndOfAudioFails(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		c := newConn(t)
		scriptReads(c, `{"type":"TranscriptText","data":"partial"}`)
		readsCloseNormally(c)
		c.EXPECT().Write(mock.Anything, mock.Anything, mock.Anything).Return(nil)
		pr, pw := io.Pipe() // audio never ends: the upload is still running
		defer func() { _ = pw.Close() }()
		_, err := (&Transcriber{}).run(context.Background(), c, pr, nil, 0)
		assert.ErrorIs(t, err, io.ErrUnexpectedEOF)
	})
}

func TestAbnormalCloseAndPCMErrorFail(t *testing.T) {
	t.Run("abnormal close", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			url, client := pipeServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				c, err := websocket.Accept(w, r, nil)
				if !assert.NoError(t, err) {
					return
				}
				for {
					_, b, err := c.Read(r.Context())
					if err != nil {
						return
					}
					if bytes.Contains(b, []byte("CloseStream")) {
						break
					}
				}
				// After CloseStream only the close code tells a final from a failure.
				_ = c.Write(r.Context(), websocket.MessageText, []byte(`{"type":"TranscriptText","data":"partial"}`))
				_ = c.Close(websocket.StatusInternalError, "boom") // the client may already be gone
			}))
			_, err := (&Transcriber{Credentials: credentials(t), URL: url, Client: client}).Transcribe(context.Background(), domain.Audio{Data: recorder.WAV(make([]byte, domain.BytesPerSecond))}, "")
			assert.ErrorIs(t, err, io.ErrUnexpectedEOF)
		})
	})
	t.Run("pcm read error", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			c := newConn(t)
			readsBlock(c) // the server never closes
			c.EXPECT().Write(mock.Anything, mock.Anything, mock.Anything).Return(nil)
			readErr := errors.New("mic unplugged")
			_, err := (&Transcriber{}).run(context.Background(), c, io.MultiReader(bytes.NewReader(make([]byte, domain.BytesPerSecond/10)), iotest.ErrReader(readErr)), nil, 0)
			assert.EqualError(t, err, "anthropic: PCM read failed")
		})
	})
}

func TestWriteFailureStopsBlockedReader(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		c := newConn(t)
		readsBlock(c)
		c.EXPECT().Write(mock.Anything, websocket.MessageText, []byte(keepAliveMsg)).Return(errors.New("broken pipe")).Once()
		var mu sync.Mutex
		var writes []connWrite
		c.EXPECT().Write(mock.Anything, mock.Anything, mock.Anything).Run(capture(&mu, &writes)).Return(nil)
		_, err := (&Transcriber{}).run(context.Background(), c, bytes.NewReader(nil), nil, 0)
		assert.Empty(t, writes, "no write after the failed one")
		require.Error(t, err)
		assert.NotErrorIs(t, err, context.Canceled)
		assert.ErrorContains(t, err, "broken pipe")
	})
}
