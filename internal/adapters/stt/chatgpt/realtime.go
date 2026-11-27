package chatgpt

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/coder/websocket"

	"bnema.dev/nefervox/internal/domain"
	"bnema.dev/nefervox/internal/ports"
)

// DefaultRealtimeURL is OpenAI's Realtime transcription WebSocket.
const DefaultRealtimeURL = "wss://api.openai.com/v1/realtime?intent=transcription"

const (
	realtimeWriteGrace = 2 * time.Second
	realtimeModel      = "gpt-live-transcribe"
	// chunkBytes is 100 ms of audio, also the shortest buffer the server commits.
	chunkBytes = domain.BytesPerSecond / 10
)

var _ ports.StreamTranscriber = (*Transcriber)(nil)

// Stream sends live PCM to the Realtime API and returns the transcript of the
// committed audio. EOF commits the buffer. Cancellation stops network
// operations; a non-interruptible pcm.Read may remain blocked until its source
// ends. Recorder readers end on Stop/Cancel. update runs only on the reader.
func (t *Transcriber) Stream(ctx context.Context, pcm io.Reader, language string, update func(string)) (string, error) {
	cred, err := t.Credentials.Credential(ctx)
	if err != nil {
		return "", err
	}
	endpoint := t.RealtimeURL
	if endpoint == "" {
		endpoint = DefaultRealtimeURL
	}
	h := http.Header{"Authorization": {"Bearer " + cred.AccessToken}}
	c, resp, err := websocket.Dial(ctx, endpoint, &websocket.DialOptions{HTTPHeader: h, HTTPClient: t.Client})
	if err != nil {
		if resp != nil {
			if resp.StatusCode == 401 || resp.StatusCode == 403 {
				return "", fmt.Errorf("chatgpt: HTTP %d: %w; run nefervox login chatgpt", resp.StatusCode, domain.ErrUnauthorized)
			}
			return "", fmt.Errorf("chatgpt: WebSocket upgrade HTTP %d", resp.StatusCode)
		}
		if ctx.Err() != nil {
			return "", ctx.Err()
		}
		return "", fmt.Errorf("chatgpt: WebSocket connection failed: %w", err)
	}
	defer func() { _ = c.CloseNow() }()
	c.SetReadLimit(1 << 20)
	if update == nil {
		update = func(string) {}
	}
	return runRealtime(ctx, c, pcm, language, update)
}

// RealtimeConn is internal WebSocket plumbing, exported only so mockery can
// generate a mock for tests that race writes against reader completion.
type RealtimeConn interface {
	Read(context.Context) (websocket.MessageType, []byte, error)
	Write(context.Context, websocket.MessageType, []byte) error
	CloseNow() error
}

func runRealtime(parent context.Context, c RealtimeConn, pcm io.Reader, language string, update func(string)) (string, error) {
	ctx, cancel := context.WithCancel(parent)
	r := &realtimeReader{conn: c, update: update, ready: make(chan struct{})}
	done := make(chan struct{})
	exited := make(chan struct{})
	var text string
	var readErr error
	go func() {
		defer close(exited)
		text, readErr = r.run(ctx)
		// Publish the result before waking a writer blocked on the socket.
		close(done)
		cancel()
		_ = c.CloseNow()
	}()
	// Stop the reader before update's owner moves on.
	defer func() { cancel(); _ = c.CloseNow(); <-exited }()

	terminal := func() (string, error) {
		<-done
		if err := parent.Err(); err != nil {
			return "", err
		}
		return text, readErr
	}
	failWrite := func(err error) (string, error) {
		// A failed write need not wake Read. Give an in-flight final or server
		// error a short grace period before shutting down the reader ourselves.
		grace := time.NewTimer(realtimeWriteGrace)
		defer grace.Stop()
		if realtimeResultReady(parent, done, grace.C) {
			// A generic closure doesn't explain an independent write error, but
			// it does explain a write interrupted by our own reader's cancel.
			if readErr != errRealtimeClosed || (ctx.Err() == context.Canceled && errors.Is(err, context.Canceled)) {
				return terminal()
			}
		}
		if parent.Err() != nil {
			return "", parent.Err()
		}
		return "", fmt.Errorf("chatgpt: send failed: %w", err)
	}
	write := func(v any) error {
		b, err := json.Marshal(v)
		if err != nil {
			return err
		}
		return c.Write(ctx, websocket.MessageText, b)
	}

	if err := write(sessionUpdate(language)); err != nil {
		return failWrite(err)
	}
	select {
	case <-r.ready:
	case <-done:
		return terminal()
	}

	type chunk struct {
		data []byte
		err  error
	}
	chunks := make(chan chunk)
	go func() {
		for {
			if ctx.Err() != nil {
				return
			}
			b := make([]byte, chunkBytes)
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

	var carry []byte // an odd trailing byte, kept until its sample completes
	total := 0
upload:
	for {
		select {
		case <-done:
			return terminal()
		case part := <-chunks:
			data := part.data
			if len(carry) != 0 {
				data = append(carry, data...)
			}
			carry = nil
			if len(data)%2 != 0 {
				carry = []byte{data[len(data)-1]}
				data = data[:len(data)-1]
			}
			if len(data) > 0 {
				total += len(data)
				msg := map[string]string{"type": "input_audio_buffer.append", "audio": base64.StdEncoding.EncodeToString(data)}
				if err := write(msg); err != nil {
					return failWrite(err)
				}
			}
			if part.err != nil {
				if part.err != io.EOF {
					select {
					case <-done:
						return terminal()
					default:
					}
					if parent.Err() != nil {
						return "", parent.Err()
					}
					return "", fmt.Errorf("chatgpt: PCM read failed")
				}
				break upload
			}
		}
	}
	// The server rejects a commit under 100 ms; such audio holds no speech.
	if total < chunkBytes {
		select {
		case <-done:
			return terminal()
		default:
			return "", parent.Err()
		}
	}
	if err := write(map[string]string{"type": "input_audio_buffer.commit"}); err != nil {
		return failWrite(err)
	}
	return terminal()
}

// realtimeResultReady gives a published result priority over a simultaneous
// grace expiration. The caller separately gives parent cancellation priority.
func realtimeResultReady(parent context.Context, done <-chan struct{}, grace <-chan time.Time) bool {
	select {
	case <-done:
		return true
	case <-parent.Done():
	case <-grace:
	}
	select {
	case <-done:
		return true
	default:
		return false
	}
}

func sessionUpdate(language string) any {
	type transcription struct {
		Model    string `json:"model"`
		Language string `json:"language,omitempty"`
	}
	type format struct {
		Type string `json:"type"`
		Rate int    `json:"rate"`
	}
	type input struct {
		Format        format        `json:"format"`
		Transcription transcription `json:"transcription"`
		TurnDetection *struct{}     `json:"turn_detection"`
	}
	type audio struct {
		Input input `json:"input"`
	}
	type session struct {
		Type  string `json:"type"`
		Audio audio  `json:"audio"`
	}
	return struct {
		Type    string  `json:"type"`
		Session session `json:"session"`
	}{"session.update", session{"transcription", audio{input{
		Format:        format{"audio/pcm", domain.SampleRate},
		Transcription: transcription{realtimeModel, language},
	}}}}
}

// realtimeReader consumes server events. It alone calls update.
type realtimeReader struct {
	conn   RealtimeConn
	update func(string)
	// ready closes on session.updated.
	ready chan struct{}
}

type realtimeEvent struct {
	Type       string `json:"type"`
	ItemID     string `json:"item_id"`
	Delta      string `json:"delta"`
	Transcript string `json:"transcript"`
	Error      *struct {
		Code string `json:"code"`
	} `json:"error"`
}

var errRealtimeClosed = fmt.Errorf("chatgpt: WebSocket closed before the transcript: %w", io.ErrUnexpectedEOF)

func (r *realtimeReader) run(ctx context.Context) (string, error) {
	// Show only the first item with deltas until the commit identifies the
	// actual target. Keep per-item text so we can switch without mixing items.
	interim := ""
	deltas := map[string]string{}
	completed := map[string]string{}
	failed := map[string]error{}
	committed := ""
	lastSent := ""
	notify := func(text string) {
		text = strings.TrimSpace(text)
		if text != lastSent {
			lastSent = text
			r.update(text)
		}
	}
	isReady := false
	for {
		typ, b, err := r.conn.Read(ctx)
		if err != nil {
			if ctx.Err() != nil {
				return "", ctx.Err()
			}
			return "", errRealtimeClosed
		}
		if typ != websocket.MessageText {
			continue
		}
		var ev realtimeEvent
		if json.Unmarshal(b, &ev) != nil {
			return "", fmt.Errorf("chatgpt: invalid server message")
		}
		switch ev.Type {
		case "session.updated":
			if !isReady {
				isReady = true
				close(r.ready)
			}
		case "input_audio_buffer.committed":
			// This is a fresh session with turn detection disabled and exactly
			// one client commit, so the only acknowledgment is for our EOF commit.
			if committed == "" && ev.ItemID != "" {
				committed = ev.ItemID
				if _, final := completed[committed]; !final && failed[committed] == nil {
					// Replace the provisional snapshot, never concatenate items.
					notify(deltas[committed])
				}
			}
		case "conversation.item.input_audio_transcription.delta":
			if ev.ItemID == "" || (committed != "" && ev.ItemID != committed) {
				continue
			}
			if interim == "" {
				interim = ev.ItemID
			}
			deltas[ev.ItemID] += ev.Delta
			if ev.ItemID == committed || (committed == "" && ev.ItemID == interim) {
				notify(deltas[ev.ItemID])
			}
		case "conversation.item.input_audio_transcription.completed":
			completed[ev.ItemID] = ev.Transcript
		case "conversation.item.input_audio_transcription.failed":
			failed[ev.ItemID] = serverError(ev)
		case "error":
			return "", serverError(ev)
		}
		if committed != "" {
			if err := failed[committed]; err != nil {
				return "", err
			}
			if final, ok := completed[committed]; ok {
				notify(final)
				return strings.TrimSpace(final), nil
			}
		}
	}
}

// serverError exposes only known event types and fixed code labels. Both
// server-provided codes and messages can contain sensitive text.
func serverError(ev realtimeEvent) error {
	label := ""
	if ev.Error != nil {
		switch ev.Error.Code {
		case "invalid_api_key", "unauthorized":
			label = "unauthorized"
		case "rate_limit_exceeded":
			label = "rate_limit_exceeded"
		case "insufficient_quota":
			label = "insufficient_quota"
		case "invalid_request_error":
			label = "invalid_request_error"
		case "server_error":
			label = "server_error"
		}
	}
	if label != "" {
		return fmt.Errorf("chatgpt: transcription failed (%s, %s)", ev.Type, label)
	}
	return fmt.Errorf("chatgpt: transcription failed (%s)", ev.Type)
}
