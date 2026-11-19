// Package upload is the HTTP plumbing shared by speech-to-text providers
// that take a multipart audio upload and answer {"text": "..."}.
package upload

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"net/textproto"
	"strings"
	"time"

	"bnema.dev/nefervox/internal/domain"
)

// maxResponse bounds the response body.
const maxResponse = 1 << 20

// Request is one transcription upload.
type Request struct {
	URL     string
	Header  http.Header
	Audio   domain.Audio
	Fields  map[string]string // empty values are skipped
	Client  *http.Client      // default: 2 minute timeout
	FileKey string            // multipart field of the audio, default "file"
}

// HTTPError is a non-2xx answer. The body is not kept: it may echo the
// request or a token.
type HTTPError struct{ Status int }

func (e *HTTPError) Error() string { return fmt.Sprintf("HTTP %d", e.Status) }

// Do sends the request and returns the trimmed text. 401 and 403 wrap
// domain.ErrUnauthorized.
func Do(ctx context.Context, r Request) (string, error) {
	var body bytes.Buffer
	w := multipart.NewWriter(&body)
	key := r.FileKey
	if key == "" {
		key = "file"
	}
	h := make(textproto.MIMEHeader)
	h.Set("Content-Disposition", fmt.Sprintf(`form-data; name=%q; filename=%q`, key, r.Audio.Filename))
	h.Set("Content-Type", r.Audio.MIMEType)
	part, err := w.CreatePart(h)
	if err != nil {
		return "", err
	}
	if _, err := part.Write(r.Audio.Data); err != nil {
		return "", err
	}
	for k, v := range r.Fields {
		if v != "" {
			if err := w.WriteField(k, v); err != nil {
				return "", err
			}
		}
	}
	if err := w.Close(); err != nil {
		return "", err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, r.URL, &body)
	if err != nil {
		return "", err
	}
	for k, vs := range r.Header {
		req.Header[k] = vs
	}
	req.Header.Set("Content-Type", w.FormDataContentType())
	req.Header.Set("Accept", "application/json")
	client := r.Client
	if client == nil {
		client = &http.Client{Timeout: 2 * time.Minute}
	}
	resp, err := client.Do(req)
	if err != nil {
		if ctx.Err() != nil {
			return "", ctx.Err()
		}
		return "", errors.New("network error")
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxResponse))
	if err != nil {
		return "", fmt.Errorf("read response: %w", err)
	}
	switch {
	case resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden:
		return "", fmt.Errorf("%w (HTTP %d)", domain.ErrUnauthorized, resp.StatusCode)
	case resp.StatusCode/100 != 2:
		return "", &HTTPError{Status: resp.StatusCode}
	}
	var out struct {
		Text string `json:"text"`
	}
	if err := json.Unmarshal(data, &out); err != nil {
		return "", errors.New("unexpected response")
	}
	return strings.TrimSpace(out.Text), nil
}
