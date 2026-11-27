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

	"github.com/coder/websocket"

	"bnema.dev/nefervox/internal/domain"
	"bnema.dev/nefervox/internal/ports"
)

// DefaultRealtimeURL is OpenAI's Realtime transcription WebSocket.
const DefaultRealtimeURL = "wss://api.openai.com/v1/realtime?intent=transcription"

const (
	realtimeModel = "gpt-live-transcribe"
	// sampleRate matches the recorder: s16le mono at 24 kHz, the Realtime minimum.
	sampleRate = 24000
	// chunkBytes is 100 ms of audio, also the shortest buffer the server commits.
	chunkBytes = sampleRate * 2 / 10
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
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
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
	return runRealtime(ctx, cancel, c, pcm, language, update)
}

func runRealtime(ctx context.Context, cancel context.CancelFunc, c *websocket.Conn, pcm io.Reader, language string, update func(string)) (string, error) {
	r := &realtimeReader{conn: c, update: update, ready: make(chan struct{})}
	done := make(chan struct{})
	var text string
	var readErr error
	go func() {
		defer close(done)
		text, readErr = r.run(ctx)
		// Wake a writer blocked on the socket.
		cancel()
		_ = c.CloseNow()
	}()
	// The reader may still run after an early return; stop it before update's
	// owner moves on.
	defer func() { cancel(); _ = c.CloseNow(); <-done }()

	// stopped reports a reader that ended before the commit: an error, or ctx.
	stopped := func() error {
		if readErr == nil {
			return fmt.Errorf("chatgpt: transcript ended before the end of audio: %w", io.ErrUnexpectedEOF)
		}
		return readErr
	}
	// fail reports a write or local failure, preferring the reader's error,
	// which explains why the socket broke.
	fail := func(err error) (string, error) {
		cancel()
		_ = c.CloseNow()
		<-done
		if readErr != nil && !errors.Is(readErr, context.Canceled) {
			return "", readErr
		}
		return "", err
	}
	write := func(v any) error {
		b, err := json.Marshal(v)
		if err != nil {
			return err
		}
		return c.Write(ctx, websocket.MessageText, b)
	}

	if err := write(sessionUpdate(language)); err != nil {
		return fail(sendErr(ctx, err))
	}
	select {
	case <-r.ready:
	case <-done:
		return "", stopped()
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
			return "", stopped()
		case part := <-chunks:
			data := append(carry, part.data...)
			carry = nil
			if len(data)%2 != 0 {
				carry = []byte{data[len(data)-1]}
				data = data[:len(data)-1]
			}
			if len(data) > 0 {
				total += len(data)
				msg := map[string]string{"type": "input_audio_buffer.append", "audio": base64.StdEncoding.EncodeToString(data)}
				if err := write(msg); err != nil {
					return fail(sendErr(ctx, err))
				}
			}
			if part.err != nil {
				if part.err != io.EOF {
					return fail(fmt.Errorf("chatgpt: PCM read failed"))
				}
				break upload
			}
		}
	}
	// The server rejects a commit under 100 ms; such audio holds no speech.
	if total < chunkBytes {
		return "", nil
	}
	if err := write(map[string]string{"type": "input_audio_buffer.commit"}); err != nil {
		return fail(sendErr(ctx, err))
	}
	<-done
	if readErr != nil {
		return "", readErr
	}
	return text, nil
}

func sendErr(ctx context.Context, err error) error {
	if ctx.Err() != nil {
		return ctx.Err()
	}
	return fmt.Errorf("chatgpt: send failed: %w", err)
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
		Format:        format{"audio/pcm", sampleRate},
		Transcription: transcription{realtimeModel, language},
	}}}}
}

// realtimeReader consumes server events. It alone calls update.
type realtimeReader struct {
	conn   *websocket.Conn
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

func (r *realtimeReader) run(ctx context.Context) (string, error) {
	var order []string            // item IDs in the order their text appeared
	deltas := map[string]string{} // accumulated deltas per item
	completed := map[string]string{}
	committed := ""
	lastSent := ""
	notify := func(text string) {
		text = strings.TrimSpace(text)
		if text != lastSent {
			lastSent = text
			r.update(text)
		}
	}
	whole := func() string {
		var b strings.Builder
		for _, id := range order {
			b.WriteString(deltas[id])
		}
		return b.String()
	}
	isReady := false
	for {
		typ, b, err := r.conn.Read(ctx)
		if err != nil {
			if ctx.Err() != nil {
				return "", ctx.Err()
			}
			return "", fmt.Errorf("chatgpt: WebSocket closed before the transcript: %w", io.ErrUnexpectedEOF)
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
			committed = ev.ItemID
		case "conversation.item.input_audio_transcription.delta":
			if _, ok := deltas[ev.ItemID]; !ok {
				order = append(order, ev.ItemID)
			}
			deltas[ev.ItemID] += ev.Delta
			notify(whole())
		case "conversation.item.input_audio_transcription.completed":
			completed[ev.ItemID] = ev.Transcript
		case "conversation.item.input_audio_transcription.failed", "error":
			return "", serverError(ev)
		}
		if committed != "" {
			if final, ok := completed[committed]; ok {
				notify(final)
				return strings.TrimSpace(final), nil
			}
		}
	}
}

// serverError keeps the event type and error code. Server messages may quote
// the transcript, which never reaches the logs.
func serverError(ev realtimeEvent) error {
	if ev.Error == nil || ev.Error.Code == "" {
		return fmt.Errorf("chatgpt: transcription failed (%s)", ev.Type)
	}
	return fmt.Errorf("chatgpt: transcription failed (%s, %s)", ev.Type, ev.Error.Code)
}
