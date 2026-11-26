package oauth

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"bnema.dev/nefervox/internal/domain"
	"bnema.dev/nefervox/internal/ports"
)

// Login implements ports.Authenticator with the browser flow.
type Login struct {
	Store    ports.CredentialStore
	Provider string // store key
	Client   Client
	// Addr overrides the configured callback listener (tests use 127.0.0.1:0).
	Addr string
	// OpenBrowser opens the URL; the URL is always printed too.
	OpenBrowser func(url string) error
	Out         io.Writer
	Timeout     time.Duration
}

var _ ports.Authenticator = (*Login)(nil)

// Login waits for the browser callback, exchanges the code and stores the
// token.
func (l *Login) Login(ctx context.Context) error {
	addr, err := callbackAddr(l.Client.Provider, l.Addr)
	if err != nil {
		return err
	}
	timeout := l.Timeout
	if timeout <= 0 {
		timeout = 5 * time.Minute
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	verifier, challenge, err := pkce()
	if err != nil {
		return err
	}
	state, err := loginState(l.Client.Provider, verifier)
	if err != nil {
		return err
	}
	ln, err := net.Listen("tcp", addr)
	if err != nil {
		return fmt.Errorf("listen on %s%s: %w", addr, l.Client.Provider.ListenerHint, err)
	}
	port := ln.Addr().(*net.TCPAddr).Port
	redirect := fmt.Sprintf("http://%s%s", net.JoinHostPort(l.Client.Provider.RedirectHost, fmt.Sprint(port)), l.Client.Provider.RedirectPath)

	codes := make(chan result, 1)
	srv := &http.Server{Handler: callback(l.Client.Provider.RedirectPath, state, codes), ReadHeaderTimeout: 10 * time.Second}
	go func() { _ = srv.Serve(ln) }()
	defer func() {
		sctx, scancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer scancel()
		shutdownServer(sctx, srv)
	}()

	link := l.Client.AuthorizeURL(redirect, challenge, state)
	// Terminal output is informational; a failed write must not abort the login.
	_, _ = fmt.Fprintf(l.Out, "Open this URL to log in to %s:\n\n  %s\n\nWaiting for the browser...\n", l.Client.Provider.DisplayName, link)
	if l.OpenBrowser != nil {
		_ = l.OpenBrowser(link) // the printed URL is the fallback
	}

	var r result
	select {
	case <-ctx.Done():
		return fmt.Errorf("login: %w", ctx.Err())
	case r = <-codes:
	}
	if r.err != nil {
		return fmt.Errorf("login: %w", r.err)
	}
	tok, err := l.Client.Exchange(ctx, r.code, verifier, redirect, state)
	if err != nil {
		return fmt.Errorf("login: %w", err)
	}
	if err := l.Store.Put(l.Provider, domain.StoredCredential{OAuth: &tok}); err != nil {
		return fmt.Errorf("save login: %w", err)
	}
	_, _ = fmt.Fprintln(l.Out, "Logged in.") // the login already succeeded
	return nil
}

type result struct {
	code string
	err  error
}

// callback answers the browser and hands over the code once.
func callback(path, state string, out chan<- result) http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc(path, func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		if q.Get("state") != state {
			// Not our browser: ignore it, the login goes on.
			http.Error(w, "state mismatch", http.StatusBadRequest)
			return
		}
		var res result
		switch {
		case q.Get("error") != "":
			res.err = fmt.Errorf("authorization denied: %q", q.Get("error"))
		case q.Get("code") == "":
			res.err = errors.New("missing authorization code")
		default:
			res.code = q.Get("code")
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		if res.err != nil {
			w.WriteHeader(http.StatusBadRequest)
			_, _ = fmt.Fprint(w, page("Login failed", "Go back to the terminal for details."))
		} else {
			_, _ = fmt.Fprint(w, page("nefervox is logged in", "You can close this tab."))
		}
		// The page is cosmetic: the result reaches the terminal through out.
		select {
		case out <- res:
		default:
		}
	})
	return mux
}

func page(title, msg string) string {
	return `<!doctype html><meta charset="utf-8"><title>nefervox</title>` +
		`<body style="font-family:monospace;background:#111;color:#eee;padding:3rem">` +
		`<h1 style="font-size:1.1rem">` + title + `</h1><p>` + msg + `</p></body>`
}

func pkce() (verifier, challenge string, err error) {
	verifier, err = random(32)
	if err != nil {
		return "", "", err
	}
	sum := sha256.Sum256([]byte(verifier))
	return verifier, base64.RawURLEncoding.EncodeToString(sum[:]), nil
}

func random(n int) (string, error) {
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(b), nil
}

func loginState(p Provider, verifier string) (string, error) {
	if p.StateIsVerifier {
		return verifier, nil
	}
	return random(16)
}

// callbackAddr validates both the advertised redirect and the listener override.
// Resolve localhost ourselves so a DNS/hosts-file change cannot expose the server.
func callbackAddr(p Provider, override string) (string, error) {
	host, err := loopbackHost(p.RedirectHost)
	if err != nil {
		return "", err
	}
	port, err := strconv.Atoi(p.RedirectPort)
	if err != nil || port < 1 || port > 65535 {
		return "", errors.New("oauth callback: invalid redirect port")
	}
	path, err := url.Parse(p.RedirectPath)
	if err != nil || !strings.HasPrefix(p.RedirectPath, "/") || strings.HasPrefix(p.RedirectPath, "//") || path.IsAbs() || path.RawQuery != "" || path.Fragment != "" || strings.ContainsAny(p.RedirectPath, "{} \t\r\n") {
		return "", errors.New("oauth callback: invalid redirect path")
	}
	if override == "" {
		return net.JoinHostPort(host, p.RedirectPort), nil
	}
	host, portString, err := net.SplitHostPort(override)
	if err != nil {
		return "", fmt.Errorf("oauth callback: invalid listener address: %w", err)
	}
	host, err = loopbackHost(host)
	if err != nil {
		return "", err
	}
	port, err = strconv.Atoi(portString)
	if err != nil || port < 0 || port > 65535 {
		return "", errors.New("oauth callback: invalid listener port")
	}
	return net.JoinHostPort(host, portString), nil
}

func loopbackHost(host string) (string, error) {
	switch host {
	case "localhost", "127.0.0.1":
		return "127.0.0.1", nil
	case "::1":
		return "::1", nil
	default:
		return "", errors.New("oauth callback: host must be localhost, 127.0.0.1, or ::1")
	}
}

func shutdownServer(ctx context.Context, srv *http.Server) {
	if err := srv.Shutdown(ctx); err != nil {
		_ = srv.Close()
	}
}
