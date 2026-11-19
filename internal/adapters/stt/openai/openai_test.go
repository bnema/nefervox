package openai

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"bnema.dev/nefervox/internal/domain"
)

func TestTranscribeSendsMultipart(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		assert.Equal(t, "/v1/audio/transcriptions", r.URL.Path)
		assert.Equal(t, "Bearer k", r.Header.Get("Authorization"))
		if !assert.NoError(t, r.ParseMultipartForm(1<<20)) {
			return
		}
		assert.Equal(t, "m", r.FormValue("model"))
		assert.Equal(t, "fr", r.FormValue("language"))
		f, _, err := r.FormFile("file")
		if !assert.NoError(t, err) {
			return
		}
		b, _ := io.ReadAll(f)
		assert.Equal(t, "RIFF", string(b))
		_, _ = io.WriteString(w, `{"text":" salut "}`)
	}))
	defer srv.Close()
	tr, err := New(Options{BaseURL: srv.URL + "/v1", Model: "m", APIKey: "k"})
	require.NoError(t, err)

	text, err := tr.Transcribe(context.Background(), domain.Audio{Data: []byte("RIFF"), Filename: "a.wav", MIMEType: "audio/wav"}, "fr")
	require.NoError(t, err)
	assert.Equal(t, "salut", text)
}

func TestMissingKey(t *testing.T) {
	_, err := New(Options{})
	assert.ErrorIs(t, err, domain.ErrNotLoggedIn)
}
