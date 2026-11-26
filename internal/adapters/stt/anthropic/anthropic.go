// Package anthropic implements Claude Code's private dictation WebSocket.
package anthropic

import (
	"context"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"time"

	"bnema.dev/nefervox/internal/domain"
	"bnema.dev/nefervox/internal/ports"
	"github.com/coder/websocket"
)

const DefaultURL = "wss://api.anthropic.com/api/ws/speech_to_text/voice_stream"

// Transcriber implements ports.Transcriber. URL and Client override transport for tests.
type Transcriber struct {
	Credentials ports.CredentialSource
	URL         string
	Client      *http.Client
}

var _ ports.Transcriber = (*Transcriber)(nil)

func (t *Transcriber) Transcribe(ctx context.Context, audio domain.Audio, language string) (string, error) {
	pcm, err := wavPCM(audio.Data)
	if err != nil {
		return "", fmt.Errorf("anthropic: %w", err)
	}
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
	for k, v := range map[string]string{"encoding": "linear16", "sample_rate": "16000", "channels": "1", "endpointing_ms": "300", "utterance_end_ms": "1000", "use_conversation_engine": "true"} {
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
		return "", fmt.Errorf("anthropic: WebSocket connection failed")
	}
	defer c.CloseNow()
	type result struct {
		text string
		err  error
	}
	done := make(chan result, 1)
	go func() { text, err := readTranscript(ctx, c); done <- result{text, err} }()
	write := func(typ websocket.MessageType, b []byte) error {
		if err := c.Write(ctx, typ, b); err != nil {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			return fmt.Errorf("anthropic: WebSocket write failed")
		}
		return nil
	}
	if err := write(websocket.MessageText, []byte(`{"type":"KeepAlive"}`)); err != nil {
		return "", err
	}
	// One writer owns both audio and keepalives, avoiding interleaved control messages.
	ticker := time.NewTicker(8 * time.Second)
	defer ticker.Stop()
	keepAlive := func() error {
		select {
		case <-ticker.C:
			return write(websocket.MessageText, []byte(`{"type":"KeepAlive"}`))
		default:
			return nil
		}
	}
	for start := 0; start < len(pcm); start += 3200 {
		if err := keepAlive(); err != nil {
			return "", err
		}
		if err := write(websocket.MessageBinary, pcm[start:min(start+3200, len(pcm))]); err != nil {
			select {
			case r := <-done:
				return r.text, r.err
			default:
				return "", err
			}
		}
	}
	if err := write(websocket.MessageText, []byte(`{"type":"CloseStream"}`)); err != nil {
		return "", err
	}
	timeout := max(10*time.Second, time.Duration(len(pcm))*time.Second/64000)
	timer := time.NewTimer(timeout)
	defer timer.Stop()
	for {
		select {
		case r := <-done:
			return r.text, r.err
		case <-ctx.Done():
			return "", ctx.Err()
		case <-timer.C:
			return "", fmt.Errorf("anthropic: timed out waiting for final transcript")
		case <-ticker.C:
			if err := write(websocket.MessageText, []byte(`{"type":"KeepAlive"}`)); err != nil {
				return "", err
			}
		}
	}
}

func readTranscript(ctx context.Context, c *websocket.Conn) (string, error) {
	var segments []string
	pending := ""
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
			return "", fmt.Errorf("anthropic: WebSocket closed unexpectedly")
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
			pending = event.Data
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
		return nil, fmt.Errorf("requires a valid WAV with PCM format 1, 16-bit, mono, 16000 Hz audio")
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
			if len(chunk) < 16 || binary.LittleEndian.Uint16(chunk) != 1 || binary.LittleEndian.Uint16(chunk[2:]) != 1 || binary.LittleEndian.Uint32(chunk[4:]) != 16000 || binary.LittleEndian.Uint16(chunk[14:]) != 16 || binary.LittleEndian.Uint16(chunk[12:]) != 2 || binary.LittleEndian.Uint32(chunk[8:]) != 32000 {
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
