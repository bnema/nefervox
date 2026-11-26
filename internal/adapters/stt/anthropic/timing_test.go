package anthropic

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net/http"
	"testing"
	"testing/synctest"
	"time"

	"github.com/coder/websocket"
	"github.com/stretchr/testify/assert"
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
		r := &connRecord{input: make(chan string)}
		done := make(chan runResult, 1)
		go func() {
			text, err := (&Transcriber{}).run(context.Background(), newConn(t, r), bytes.NewReader(nil), nil, 8*time.Second)
			done <- runResult{text, err, time.Now()}
		}()
		synctest.Wait() // upload finished: the quiet wait has started
		var last time.Time
		for _, text := range []string{"one", "one two", "one two three"} {
			r.input <- `{"type":"TranscriptText","data":"` + text + `"}`
			synctest.Wait()
			last = time.Now()
			// Each change restarts the 8s quiet interval: 4s later the timer
			// re-arms for the remaining 4s instead of finalizing.
			time.Sleep(4 * time.Second)
			synctest.Wait()
			_, sent := r.sent("CloseStream")
			require.False(t, sent, "CloseStream before the transcript was quiet")
		}
		time.Sleep(4*time.Second - time.Nanosecond)
		synctest.Wait()
		_, sent := r.sent("CloseStream")
		require.False(t, sent, "CloseStream before 8s of quiet")
		time.Sleep(time.Nanosecond)
		synctest.Wait()
		at, sent := r.sent("CloseStream")
		require.True(t, sent, "CloseStream missing after 8s of quiet")
		assert.Equal(t, 8*time.Second, at.Sub(last))
		close(r.input)
		res := <-done
		require.NoError(t, res.err)
		assert.Equal(t, "one two three", res.text)
	})
}

func TestFinalizeDeadlineInterruptsKeepAlive(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var entered time.Time
		r := &connRecord{input: make(chan string)}
		// The second KeepAlive, sent while waiting for the final transcript,
		// stalls until its context ends.
		r.hook = func(ctx context.Context, kind string, n int) error {
			if kind == "KeepAlive" && n == 2 {
				entered = time.Now()
				<-ctx.Done()
				return ctx.Err()
			}
			return nil
		}
		done := make(chan runResult, 1)
		go func() {
			_, err := (&Transcriber{}).run(context.Background(), newConn(t, r), bytes.NewReader(nil), nil, 0)
			done <- runResult{err: err, at: time.Now()}
		}()
		res := <-done
		closeAt, sent := r.sent("CloseStream")
		require.True(t, sent)
		require.False(t, entered.IsZero(), "KeepAlive not sent while finalizing")
		assert.Less(t, entered.Sub(closeAt), 10*time.Second)
		assert.ErrorContains(t, res.err, "timed out")
		// The 10s final deadline interrupts the stalled KeepAlive.
		assert.Equal(t, 10*time.Second, res.at.Sub(closeAt))
	})
}

func TestTranscribeQuietDurationGate(t *testing.T) {
	for _, size := range []int{120 * 32000, 120*32000 + 2} {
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
				if size > 120*32000 {
					assert.Equal(t, 8*time.Second, closedAt.Sub(start))
				} else {
					assert.Zero(t, closedAt.Sub(start))
				}
			})
		})
	}
}

func TestNormalCloseBeforeEndOfAudioFails(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := &connRecord{input: make(chan string, 1)}
		r.input <- `{"type":"TranscriptText","data":"partial"}`
		close(r.input)
		pr, pw := io.Pipe() // audio never ends: the upload is still running
		defer func() { _ = pw.Close() }()
		_, err := (&Transcriber{}).run(context.Background(), newConn(t, r), pr, nil, 0)
		assert.ErrorIs(t, err, io.ErrUnexpectedEOF)
	})
}

func TestWriteFailureStopsBlockedReader(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := &connRecord{input: make(chan string)} // Read blocks until ctx is done
		r.hook = func(context.Context, string, int) error { return errors.New("broken pipe") }
		_, err := (&Transcriber{}).run(context.Background(), newConn(t, r), bytes.NewReader(nil), nil, 0)
		require.Error(t, err)
		assert.NotErrorIs(t, err, context.Canceled)
		assert.ErrorContains(t, err, "broken pipe")
	})
}
