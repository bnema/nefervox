// Package anthropic implements Claude Code's private dictation WebSocket.
package anthropic

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"bnema.dev/nefervox/internal/domain"
	"bnema.dev/nefervox/internal/ports"
	"github.com/coder/websocket"
)

const DefaultURL = "wss://api.anthropic.com/api/ws/speech_to_text/voice_stream"

const (
	// sampleRate matches the recorder: s16le mono at 24 kHz.
	sampleRate     = 24000
	bytesPerSecond = sampleRate * 2
)

// Transcriber implements ports.Transcriber. URL and Client override transport for tests.
type Transcriber struct {
	Credentials ports.CredentialSource
	URL         string
	Client      *http.Client
	// Quiet is the unchanged-transcript interval before CloseStream; zero uses 8s.
	Quiet time.Duration
}

var _ ports.Transcriber = (*Transcriber)(nil)
var _ ports.StreamTranscriber = (*Transcriber)(nil)

func (t *Transcriber) Transcribe(ctx context.Context, audio domain.Audio, language string) (string, error) {
	pcm, err := wavPCM(audio.Data)
	if err != nil {
		return "", fmt.Errorf("anthropic: %w", err)
	}
	quiet := t.Quiet
	if quiet <= 0 {
		quiet = 8 * time.Second
	}
	if time.Duration(len(pcm))*time.Second/bytesPerSecond <= 120*time.Second {
		quiet = 0
	}
	return t.stream(ctx, bytes.NewReader(pcm), language, nil, quiet)
}

// Stream sends live PCM. EOF finalizes immediately. Cancellation stops network
// operations; a non-interruptible pcm.Read may remain blocked until its source
// ends. Recorder readers end on Stop/Cancel. Callbacks run only on the reader.
func (t *Transcriber) Stream(ctx context.Context, pcm io.Reader, language string, update func(string)) (string, error) {
	return t.stream(ctx, pcm, language, update, 0)
}

func (t *Transcriber) stream(ctx context.Context, pcm io.Reader, language string, update func(string), quiet time.Duration) (string, error) {
	cred, err := t.Credentials.Credential(ctx)
	if err != nil {
		return "", err
	}
	endpoint := t.URL
	if endpoint == "" {
		endpoint = DefaultURL
	}
	u, err := url.Parse(endpoint)
	if err != nil {
		return "", fmt.Errorf("anthropic: invalid endpoint")
	}
	q := u.Query()
	for k, v := range map[string]string{"encoding": "linear16", "sample_rate": fmt.Sprint(sampleRate), "channels": "1", "endpointing_ms": "300", "utterance_end_ms": "1000", "use_conversation_engine": "true"} {
		q.Set(k, v)
	}
	q.Del("language")
	if language != "" {
		q.Set("language", language)
	}
	u.RawQuery = q.Encode()
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	h := http.Header{"Authorization": {"Bearer " + cred.AccessToken}, "X-App": {"cli"}}
	c, resp, err := websocket.Dial(ctx, u.String(), &websocket.DialOptions{HTTPHeader: h, HTTPClient: t.Client})
	if err != nil {
		if resp != nil {
			if resp.StatusCode == 401 || resp.StatusCode == 403 {
				return "", fmt.Errorf("anthropic: HTTP %d: %w; run nefervox login anthropic", resp.StatusCode, domain.ErrUnauthorized)
			}
			return "", fmt.Errorf("anthropic: WebSocket upgrade HTTP %d", resp.StatusCode)
		}
		if ctx.Err() != nil {
			return "", ctx.Err()
		}
		return "", fmt.Errorf("anthropic: WebSocket connection failed: %w", err)
	}
	return t.run(ctx, c, pcm, update, quiet)
}

// VoiceConn is internal plumbing: the WebSocket operations run uses. It is
// exported only so its mock can be generated for tests of writes racing reader
// completion.
type VoiceConn interface {
	Read(context.Context) (websocket.MessageType, []byte, error)
	Write(context.Context, websocket.MessageType, []byte) error
	CloseNow() error
}

func (t *Transcriber) run(parent context.Context, c VoiceConn, pcm io.Reader, callback func(string), quiet time.Duration) (string, error) {
	ctx, cancel := context.WithCancel(parent)
	var text string
	var readErr error
	done := make(chan struct{})
	exited := make(chan struct{})
	var finalCtx context.Context
	// closeSent is set just before the CloseStream write: a normal close racing
	// that write is a legitimate end, one before it truncates the transcript.
	var closeSent atomic.Bool
	var mu sync.Mutex
	lastChange := time.Now()
	changed := make(chan struct{}, 1)
	update := func(text string) {
		if callback != nil {
			callback(text)
		}
		mu.Lock()
		lastChange = time.Now()
		mu.Unlock()
		select {
		case changed <- struct{}{}:
		default:
		}
	}
	go func() {
		defer close(exited)
		text, readErr = readTranscript(ctx, c, update)
		// Publish the result before interrupting a potentially blocked writer.
		close(done)
		cancel()
		_ = c.CloseNow()
	}()
	defer func() { cancel(); _ = c.CloseNow(); <-exited }()
	terminal := func() (string, error) {
		<-done
		if parent.Err() != nil {
			return "", parent.Err()
		}
		if finalCtx != nil && finalCtx.Err() == context.DeadlineExceeded {
			return "", fmt.Errorf("anthropic: timed out waiting for final transcript")
		}
		if readErr == nil && !closeSent.Load() {
			return "", fmt.Errorf("anthropic: WebSocket closed before the end of audio: %w", io.ErrUnexpectedEOF)
		}
		return text, readErr
	}
	write := func(wctx context.Context, typ websocket.MessageType, b []byte) error {
		return c.Write(wctx, typ, b)
	}
	failWrite := func(writeErr error) (string, error) {
		// coder/websocket does not close the connection on every write failure,
		// so Read may never wake. Give a normal close already being read a short
		// grace to deliver its transcript, then stop the reader.
		grace := time.NewTimer(2 * time.Second)
		defer grace.Stop()
		select {
		case <-done:
		case <-grace.C:
			cancel()
			_ = c.CloseNow()
			<-done
			// The reader saw our cancel, not the user's: report the write failure.
			if parent.Err() != nil {
				return "", parent.Err()
			}
			return "", fmt.Errorf("anthropic: send failed: %w", writeErr)
		}
		return terminal()
	}
	ticker := time.NewTicker(8 * time.Second)
	defer ticker.Stop()
	keepAlive := func(wctx context.Context) error {
		return write(wctx, websocket.MessageText, []byte(`{"type":"KeepAlive"}`))
	}
	if err := keepAlive(ctx); err != nil {
		return failWrite(err)
	}
	// A single producer bounds buffering to one chunk and never sends after
	// cancellation. io.Reader itself has no cancellation contract.
	type chunk struct {
		data []byte
		err  error
	}
	chunks := make(chan chunk)
	go func() {
		for {
			select {
			case <-ctx.Done():
				return
			default:
			}
			b := make([]byte, 3200)
			n, err := pcm.Read(b)
			select {
			case chunks <- chunk{b[:n], err}:
			case <-ctx.Done():
				return
			}
			if err != nil {
				return
			}
		}
	}()
	total := 0
upload:
	for {
		select {
		case <-done:
			return terminal()
		case <-ctx.Done():
			return terminal()
		case <-ticker.C:
			if err := keepAlive(ctx); err != nil {
				return failWrite(err)
			}
		case part := <-chunks:
			if len(part.data) > 0 {
				total += len(part.data)
				if err := write(ctx, websocket.MessageBinary, part.data); err != nil {
					return failWrite(err)
				}
			}
			if part.err != nil {
				if part.err != io.EOF {
					return "", fmt.Errorf("anthropic: PCM read failed")
				}
				break upload
			}
		}
	}
	// Start the silent-audio grace period after upload, not at connection time.
	mu.Lock()
	lastChange = time.Now()
	mu.Unlock()
	quietTimer := time.NewTimer(quiet)
	defer quietTimer.Stop()
	duration := time.Duration(total) * time.Second / bytesPerSecond
	drainCtx, drainCancel := context.WithTimeout(ctx, max(30*time.Second, duration))
	defer drainCancel()
	// Drain writes are bounded too; finalization also cancels the reader.

waitQuiet:
	for quiet > 0 {
		select {
		case <-done:
			return terminal()
		case <-drainCtx.Done():
			break waitQuiet
		case <-changed:
			mu.Lock()
			remaining := time.Until(lastChange.Add(quiet))
			mu.Unlock()
			quietTimer.Reset(max(0, remaining))
		case <-quietTimer.C:
			mu.Lock()
			remaining := time.Until(lastChange.Add(quiet))
			mu.Unlock()
			if remaining <= 0 {
				break waitQuiet
			}
			quietTimer.Reset(remaining)
		case <-ticker.C:
			if err := keepAlive(drainCtx); err != nil {
				return failWrite(err)
			}
		}
	}

	// Reaching the overall drain bound still finalizes, rather than silently
	// succeeding with whatever text has arrived. Parent cancellation wins.
	if ctx.Err() != nil {
		return terminal()
	}
	var finalCancel context.CancelFunc
	finalCtx, finalCancel = context.WithTimeout(ctx, max(10*time.Second, duration/2))
	defer finalCancel()
	stopFinal := context.AfterFunc(finalCtx, cancel)
	defer stopFinal()
	closeSent.Store(true)
	if err := write(finalCtx, websocket.MessageText, []byte(`{"type":"CloseStream"}`)); err != nil {
		return failWrite(err)
	}
	for {
		select {
		case <-done:
			if finalCtx.Err() == context.DeadlineExceeded && parent.Err() == nil {
				return "", fmt.Errorf("anthropic: timed out waiting for final transcript")
			}
			return terminal()
		case <-finalCtx.Done():
			cancel()
			return terminal()
		case <-ticker.C:
			if err := keepAlive(finalCtx); err != nil {
				return failWrite(err)
			}
		}
	}
}

func readTranscript(ctx context.Context, c VoiceConn, update func(string)) (string, error) {
	var segments []string
	pending := ""
	lastSent := ""
	whole := func() string {
		parts := append([]string{}, segments...)
		if p := strings.TrimSpace(pending); p != "" {
			parts = append(parts, p)
		}
		return strings.Join(parts, " ")
	}
	notify := func() {
		text := whole()
		if text != lastSent {
			lastSent = text
			update(text)
		}
	}
	commit := func() {
		if s := strings.TrimSpace(pending); s != "" {
			segments = append(segments, s)
		}
		pending = ""
	}
	for {
		typ, b, err := c.Read(ctx)
		if err != nil {
			if ctx.Err() != nil {
				return "", ctx.Err()
			}
			if websocket.CloseStatus(err) == websocket.StatusNormalClosure {
				commit()
				return strings.Join(segments, " "), nil
			}
			return "", fmt.Errorf("anthropic: WebSocket closed unexpectedly: %w", io.ErrUnexpectedEOF)
		}
		if typ != websocket.MessageText {
			continue
		}
		var event struct {
			Type string `json:"type"`
			Data string `json:"data"`
		}
		if json.Unmarshal(b, &event) != nil {
			return "", fmt.Errorf("anthropic: invalid server message")
		}
		switch event.Type {
		case "TranscriptText", "TranscriptInterim":
			if pending != event.Data {
				pending = event.Data
				notify()
			}
		case "TranscriptEndpoint":
			commit()
		case "TranscriptError", "error":
			// Server descriptions may contain sensitive data; do not expose them to logs.
			return "", fmt.Errorf("anthropic: transcription failed (%s)", event.Type)
		}
	}
}

// wavPCM walks RIFF chunks, including padding and optional metadata chunks.
func wavPCM(b []byte) ([]byte, error) {
	bad := func() ([]byte, error) {
		return nil, fmt.Errorf("requires a valid WAV with PCM format 1, 16-bit, mono, %d Hz audio", sampleRate)
	}
	if len(b) < 12 || string(b[:4]) != "RIFF" || string(b[8:12]) != "WAVE" {
		return bad()
	}
	size := uint64(binary.LittleEndian.Uint32(b[4:8])) + 8
	if size > uint64(len(b)) || size < 12 {
		return bad()
	}
	b = b[:int(size)]
	var pcm []byte
	validFmt := false
	for off := 12; off < len(b); {
		if len(b)-off < 8 {
			return bad()
		}
		n := uint64(binary.LittleEndian.Uint32(b[off+4 : off+8]))
		start := off + 8
		if n > uint64(len(b)-start) {
			return bad()
		}
		chunk := b[start : start+int(n)]
		switch string(b[off : off+4]) {
		case "fmt ":
			if len(chunk) < 16 || binary.LittleEndian.Uint16(chunk) != 1 || binary.LittleEndian.Uint16(chunk[2:]) != 1 || binary.LittleEndian.Uint32(chunk[4:]) != sampleRate || binary.LittleEndian.Uint16(chunk[14:]) != 16 || binary.LittleEndian.Uint16(chunk[12:]) != 2 || binary.LittleEndian.Uint32(chunk[8:]) != bytesPerSecond {
				return bad()
			}
			validFmt = true
		case "data":
			if pcm != nil {
				return bad()
			}
			pcm = chunk
		}
		off = start + int(n) + int(n%2)
		if off > len(b) {
			return bad()
		}
	}
	if !validFmt || len(pcm) == 0 || len(pcm)%2 != 0 {
		return bad()
	}
	return pcm, nil
}
