package anthropic

import (
	"bytes"
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"bnema.dev/nefervox/internal/adapters/recorder"
	"bnema.dev/nefervox/internal/domain"
	"github.com/coder/websocket"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type clockEvent struct {
	kind   string
	d      time.Duration
	timer  *manualTimer
	expire context.CancelFunc
}
type manualClock struct {
	mu      sync.Mutex
	now     time.Time
	events  chan clockEvent
	ticker  *manualTimer
	onFinal func()
}
type manualTimer struct {
	clock *manualClock
	ch    chan time.Time
}

func newManualClock() *manualClock {
	return &manualClock{now: time.Unix(100, 0), events: make(chan clockEvent, 100)}
}
func (c *manualClock) Now() time.Time          { c.mu.Lock(); defer c.mu.Unlock(); return c.now }
func (c *manualClock) advance(d time.Duration) { c.mu.Lock(); c.now = c.now.Add(d); c.mu.Unlock() }
func (c *manualClock) Timer(d time.Duration) protocolTimer {
	t := &manualTimer{c, make(chan time.Time, 1)}
	c.events <- clockEvent{kind: "timer", d: d, timer: t}
	return t
}
func (c *manualClock) Ticker(d time.Duration) protocolTimer {
	t := &manualTimer{c, make(chan time.Time, 1)}
	c.ticker = t
	return t
}
func (c *manualClock) tick() { c.ticker.ch <- c.Now() }

// DeadlineExceeded is represented explicitly so terminal error precedence is tested.
type deadlineContext struct {
	context.Context
	expired chan struct{}
}

func (c deadlineContext) Err() error {
	select {
	case <-c.expired:
		return context.DeadlineExceeded
	default:
		return c.Context.Err()
	}
}
func (c *manualClock) Timeout(parent context.Context, d time.Duration) (context.Context, context.CancelFunc) {
	ctx, cancel := context.WithCancel(parent)
	expired := make(chan struct{})
	var once sync.Once
	expire := func() { once.Do(func() { close(expired); cancel() }) }
	c.events <- clockEvent{kind: "timeout", d: d, expire: expire}
	if d == 10*time.Second && c.onFinal != nil {
		c.onFinal()
	}
	return deadlineContext{ctx, expired}, cancel
}
func (t *manualTimer) C() <-chan time.Time { return t.ch }
func (t *manualTimer) Reset(d time.Duration) {
	t.clock.events <- clockEvent{kind: "reset", d: d, timer: t}
}
func (t *manualTimer) Stop() {}
func event(t *testing.T, c *manualClock, kind string) clockEvent {
	t.Helper()
	for {
		select {
		case e := <-c.events:
			if e.kind == kind {
				return e
			}
		case <-time.After(3 * time.Second):
			t.Fatal("timing event missing: " + kind)
			return clockEvent{}
		}
	}
}

type enteredReader struct {
	io.Reader
	entered chan struct{}
	once    sync.Once
}

func (r *enteredReader) Read(b []byte) (int, error) {
	r.once.Do(func() { close(r.entered) })
	return r.Reader.Read(b)
}

func TestQuietBeforeCloseStream(t *testing.T) {
	clk := newManualClock()
	input := make(chan string)
	processed := make(chan struct{})
	c := &scriptConn{input: input, processed: processed, writes: make(chan string, 10)}
	done := make(chan string, 1)
	go func() {
		text, err := (&Transcriber{clock: clk}).run(context.Background(), c, bytes.NewReader(nil), nil, 8*time.Second)
		if err != nil {
			done <- err.Error()
		} else {
			done <- text
		}
	}()
	e := event(t, clk, "timer")
	for _, text := range []string{"one", "one two", "one two three"} {
		input <- `{"type":"TranscriptText","data":"` + text + `"}`
		<-processed // the next Read proves the previous update has been processed
		reset := event(t, clk, "reset")
		assert.Equal(t, 8*time.Second, reset.d)
		clk.advance(4 * time.Second)
		e.timer.ch <- clk.Now()
		reset = event(t, clk, "reset")
		assert.Equal(t, 4*time.Second, reset.d)
	}
	clk.advance(4 * time.Second)
	e.timer.ch <- clk.Now()
	for <-c.writes != "CloseStream" {
	}
	close(input)
	assert.Equal(t, "one two three", <-done)
}

type scriptConn struct {
	input     chan string
	processed chan struct{}
	writes    chan string
	step      int
}

func (c *scriptConn) Read(ctx context.Context) (websocket.MessageType, []byte, error) {
	if c.step > 0 && c.processed != nil {
		select {
		case c.processed <- struct{}{}:
		case <-ctx.Done():
			return 0, nil, ctx.Err()
		}
	}
	select {
	case s, ok := <-c.input:
		if !ok {
			return 0, nil, websocket.CloseError{Code: 1000}
		}
		c.step++
		return websocket.MessageText, []byte(s), nil
	case <-ctx.Done():
		return 0, nil, ctx.Err()
	}
}
func (c *scriptConn) Write(ctx context.Context, typ websocket.MessageType, b []byte) error {
	if typ == websocket.MessageText {
		var kind string
		if bytes.Contains(b, []byte("CloseStream")) {
			kind = "CloseStream"
		} else {
			kind = "KeepAlive"
		}
		c.writes <- kind
	}
	return nil
}
func (c *scriptConn) CloseNow() error { return nil }

type blockedKeepAlive struct {
	scriptConn
	entered chan struct{}
	count   int
}

func (c *blockedKeepAlive) Write(ctx context.Context, typ websocket.MessageType, b []byte) error {
	if bytes.Contains(b, []byte("KeepAlive")) {
		c.count++
		if c.count == 2 {
			close(c.entered)
			<-ctx.Done()
			return ctx.Err()
		}
	}
	return c.scriptConn.Write(ctx, typ, b)
}
func TestFinalizeDeadlineInterruptsKeepAlive(t *testing.T) {
	clk := newManualClock()
	c := &blockedKeepAlive{scriptConn: scriptConn{input: make(chan string), writes: make(chan string, 10)}, entered: make(chan struct{})}
	done := make(chan error, 1)
	go func() {
		_, err := (&Transcriber{clock: clk}).run(context.Background(), c, bytes.NewReader(nil), nil, 0)
		done <- err
	}()
	final := event(t, clk, "timeout")
	if final.d != 10*time.Second {
		final = event(t, clk, "timeout")
	}
	require.Equal(t, 10*time.Second, final.d)
	clk.tick()
	<-c.entered
	final.expire()
	select {
	case err := <-done:
		assert.ErrorContains(t, err, "timed out")
	case <-time.After(3 * time.Second):
		t.Fatal("KeepAlive not interrupted")
	}
}

func TestTranscribeQuietDurationGate(t *testing.T) {
	for _, size := range []int{120 * 32000, 120*32000 + 2} {
		t.Run(time.Duration(size).String(), func(t *testing.T) {
			clk := newManualClock()
			closed := make(chan struct{})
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
					if bytes.Contains(b, []byte("CloseStream")) {
						close(closed)
						_ = c.Close(1000, "")
						return
					}
				}
			}))
			defer srv.Close()
			done := make(chan error, 1)
			go func() {
				_, err := (&Transcriber{Credentials: credentials{}, URL: srv.URL, clock: clk}).Transcribe(context.Background(), domain.Audio{Data: recorder.WAV(make([]byte, size))}, "")
				done <- err
			}()
			timer := event(t, clk, "timer")
			if size > 120*32000 {
				assert.Equal(t, 8*time.Second, timer.d)
				clk.advance(timer.d)
				timer.timer.ch <- clk.Now()
			} else {
				assert.Zero(t, timer.d)
			}
			select {
			case <-closed:
			case <-time.After(3 * time.Second):
				t.Fatal("CloseStream missing")
			}
			require.NoError(t, <-done)
		})
	}
}
