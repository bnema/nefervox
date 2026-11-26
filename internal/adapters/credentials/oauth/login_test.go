package oauth

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestCallbackResults(t *testing.T) {
	for _, tc := range []struct {
		name, query, code, err string
		status                 int
	}{
		{"code", "state=s&code=c", "c", "", http.StatusOK},
		{"denied", "state=s&error=access_denied", "", `authorization denied: "access_denied"`, http.StatusBadRequest},
		{"missing code", "state=s", "", "missing authorization code", http.StatusBadRequest},
	} {
		t.Run(tc.name, func(t *testing.T) {
			out := make(chan result, 1)
			w := httptest.NewRecorder()
			callback("/cb", "s", out).ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/cb?"+tc.query, nil))
			assert.Equal(t, tc.status, w.Code)
			res := <-out
			assert.Equal(t, tc.code, res.code)
			if tc.err == "" {
				assert.NoError(t, res.err)
			} else {
				assert.EqualError(t, res.err, tc.err)
			}
		})
	}
	t.Run("wrong state is ignored", func(t *testing.T) {
		out := make(chan result, 1)
		w := httptest.NewRecorder()
		callback("/cb", "s", out).ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/cb?state=x&code=c", nil))
		assert.Equal(t, http.StatusBadRequest, w.Code)
		assert.Empty(t, out)
	})
}

func TestCallbackAddressValidation(t *testing.T) {
	valid := Provider{RedirectHost: "localhost", RedirectPort: "53692", RedirectPath: "/callback"}
	for _, host := range []string{"", "0.0.0.0", "::", "192.168.1.2", "example.com", "localhost.example.com"} {
		t.Run("host="+host, func(t *testing.T) {
			p := valid
			p.RedirectHost = host
			err := (&Login{Client: Client{Provider: p}, Out: io.Discard}).Login(context.Background())
			require.ErrorContains(t, err, "host must be")
		})
	}
	for _, host := range []string{"localhost", "127.0.0.1", "::1"} {
		p := valid
		p.RedirectHost = host
		_, err := callbackAddr(p, "")
		require.NoError(t, err)
	}
	for _, port := range []string{"", "0", "-1", "65536", "http"} {
		p := valid
		p.RedirectPort = port
		_, err := callbackAddr(p, "")
		require.ErrorContains(t, err, "redirect port")
	}
	for _, path := range []string{"", "callback", "//evil/cb", "/cb?query=yes", "/cb#fragment", "/{bad", "/has space"} {
		p := valid
		p.RedirectPath = path
		_, err := callbackAddr(p, "")
		require.ErrorContains(t, err, "redirect path")
	}
	for _, addr := range []string{":0", "0.0.0.0:0", "[::]:0", "example.com:80", "127.0.0.1:bad", "127.0.0.1:65536"} {
		_, err := callbackAddr(valid, addr)
		require.Error(t, err, addr)
	}
	addr, err := callbackAddr(valid, "localhost:0")
	require.NoError(t, err)
	assert.Equal(t, "127.0.0.1:0", addr)
}

func TestShutdownForceClosesActiveConnection(t *testing.T) {
	started := make(chan struct{})
	stopped := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		close(started)
		<-r.Context().Done()
		close(stopped)
	}))
	defer srv.Close()
	done := make(chan struct{})
	go func() {
		defer close(done)
		resp, err := srv.Client().Get(srv.URL)
		if err == nil {
			_ = resp.Body.Close() // response unused; only the request matters
		}
	}()
	// Real loopback I/O: shutdownServer acts on a real http.Server and its
	// sockets, which synctest cannot see through. Plain waits suffice; the
	// go test timeout catches a hang.
	<-started
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	shutdownServer(ctx, srv.Config)
	<-stopped // active connection force-closed
	<-done    // client released
}
