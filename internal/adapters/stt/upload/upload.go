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
	"net/url"
	"strings"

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
	Client  *http.Client      // optional; redirects are never followed; ctx bounds the request
	FileKey string            // multipart field of the audio, default "file"
}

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
		return "", errors.New("invalid request URL") // the cause can quote a password
	}
	for k, vs := range r.Header {
		req.Header[k] = vs
	}
	req.Header.Set("Content-Type", w.FormDataContentType())
	req.Header.Set("Accept", "application/json")
	var client http.Client // a copy: the caller's client is not modified
	if r.Client != nil {
		client = *r.Client
	}
	client.Transport = noRedirect{client.Transport}
	resp, err := client.Do(req)
	if err != nil {
		if ctx.Err() != nil {
			return "", ctx.Err()
		}
		return "", fmt.Errorf("send: %w", withoutURL(err))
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
		// The body is not kept: it may echo the request or a token.
		return "", fmt.Errorf("HTTP %d", resp.StatusCode)
	}
	var out struct {
		Text string `json:"text"`
	}
	if err := json.Unmarshal(data, &out); err != nil {
		return "", errors.New("unexpected response")
	}
	return strings.TrimSpace(out.Text), nil
}

// noRedirect removes the Location of redirects, so that http.Client returns them
// as they are: following one could send the credentials and the audio to another
// host. CheckRedirect is not enough, as the error for a malformed Location
// quotes it.
type noRedirect struct{ next http.RoundTripper } // nil means http.DefaultTransport

func (t noRedirect) RoundTrip(req *http.Request) (*http.Response, error) {
	next := t.next
	if next == nil {
		next = http.DefaultTransport
	}
	resp, err := next.RoundTrip(req)
	if err != nil {
		return resp, err
	}
	if resp.StatusCode/100 == 3 {
		resp.Header.Del("Location")
	}
	return resp, nil
}

// withoutURL drops the request URL that net/http puts around an error, and keeps
// the cause.
func withoutURL(err error) error {
	var ue *url.Error
	if errors.As(err, &ue) && ue.Err != nil {
		return ue.Err
	}
	return err
}
