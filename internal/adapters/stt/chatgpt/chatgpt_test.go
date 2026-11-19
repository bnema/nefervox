package chatgpt

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"

	"bnema.dev/nefervox/internal/domain"
	portsmocks "bnema.dev/nefervox/internal/mocks/ports"
)

var audio = domain.Audio{Data: []byte("RIFF"), Filename: "a.wav", MIMEType: "audio/wav"}

func TestTranscribe(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		assert.Equal(t, "/backend-api/transcribe", r.URL.Path)
		assert.Equal(t, "Bearer tok", r.Header.Get("Authorization"))
		assert.Equal(t, "acc", r.Header.Get("ChatGPT-Account-Id"))
		if !assert.NoError(t, r.ParseMultipartForm(1<<20)) {
			return
		}
		assert.Equal(t, "fr", r.FormValue("language"))
		f, fh, err := r.FormFile("file")
		if !assert.NoError(t, err) {
			return
		}
		assert.Equal(t, "audio/wav", fh.Header.Get("Content-Type"))
		b, _ := io.ReadAll(f)
		assert.Equal(t, "RIFF", string(b))
		_, _ = io.WriteString(w, `{"text":" Bonjour. "}`)
	}))
	defer srv.Close()
	creds := portsmocks.NewMockCredentialSource(t)
	creds.EXPECT().Credential(mock.Anything).Return(domain.Credential{AccessToken: "tok", AccountID: "acc"}, nil)

	text, err := (&Transcriber{Credentials: creds, BaseURL: srv.URL + "/backend-api"}).Transcribe(context.Background(), audio, "fr")
	require.NoError(t, err)
	assert.Equal(t, "Bonjour.", text)
}

func TestUnauthorized(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(401) }))
	defer srv.Close()
	creds := portsmocks.NewMockCredentialSource(t)
	creds.EXPECT().Credential(mock.Anything).Return(domain.Credential{AccessToken: "tok"}, nil)

	_, err := (&Transcriber{Credentials: creds, BaseURL: srv.URL}).Transcribe(context.Background(), audio, "")
	assert.ErrorIs(t, err, domain.ErrUnauthorized)
}
