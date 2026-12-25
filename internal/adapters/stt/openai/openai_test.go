package openai

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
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

// A redirect would send the audio, and on a subdomain the API key, to another
// host.
func TestRedirectsAreNotFollowed(t *testing.T) {
	var leaked atomic.Bool
	other := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { leaked.Store(true) }))
	defer other.Close()
	redirect := func(location string) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Location", location)
			w.WriteHeader(http.StatusTemporaryRedirect)
		})
	}
	plain := httptest.NewServer(redirect(other.URL))
	defer plain.Close()
	malformed := httptest.NewServer(redirect("http://host:bad port/?token=secret"))
	defer malformed.Close()
	// Only the client of this server trusts its certificate, and that client
	// accepts redirects.
	secure := httptest.NewTLSServer(redirect(other.URL))
	defer secure.Close()
	client := secure.Client()
	var asked int
	client.CheckRedirect = func(*http.Request, []*http.Request) error { asked++; return nil }
	transport := client.Transport

	for name, o := range map[string]Options{
		"default client":     {BaseURL: plain.URL},
		"injected client":    {BaseURL: secure.URL, Client: client},
		"malformed location": {BaseURL: malformed.URL},
	} {
		t.Run(name, func(t *testing.T) {
			o.APIKey = "k"
			tr, err := New(o)
			require.NoError(t, err)
			_, err = tr.Transcribe(t.Context(), domain.Audio{Data: []byte("RIFF")}, "")
			require.EqualError(t, err, "openai: HTTP 307")
			assert.False(t, leaked.Load(), "the redirect target must never be contacted")
		})
	}
	assert.Same(t, transport, client.Transport, "the caller's client must not change")
	assert.Zero(t, asked, "the redirect must not reach the caller's policy")
	require.NoError(t, client.CheckRedirect(nil, nil))
	assert.Equal(t, 1, asked, "the caller's policy must stay in place")
}

func TestErrorsHoldNoURL(t *testing.T) {
	srv := httptest.NewServer(http.NotFoundHandler())
	srv.Close() // refuses connections
	for _, base := range []string{
		srv.URL + "/private-path",
		"http://user:private-path@host:bad port/",
		"http://user:private-path/x@host/", // the unescaped slash makes the password a port
	} {
		tr, err := New(Options{BaseURL: base, APIKey: "k"})
		require.NoError(t, err)
		_, err = tr.Transcribe(t.Context(), domain.Audio{Data: []byte("RIFF")}, "")
		require.Error(t, err)
		assert.NotContains(t, err.Error(), "private-path")
	}
}

func TestMissingKey(t *testing.T) {
	_, err := New(Options{})
	assert.ErrorIs(t, err, domain.ErrNotLoggedIn)
}
