package chatgptoauth

import (
	"context"
	"io"
	"time"

	"bnema.dev/nefervox/internal/adapters/credentials/oauth"
	"bnema.dev/nefervox/internal/ports"
)

const DefaultAddr = "localhost:1455"

// Login implements ports.Authenticator with the browser flow.
type Login struct {
	Store    ports.CredentialStore
	Provider string // store key
	Client   Client
	// Addr is the callback listener; only DefaultAddr matches the
	// registered redirect URI. Tests use 127.0.0.1:0.
	Addr string
	// OpenBrowser opens the URL; the URL is always printed too.
	OpenBrowser func(url string) error
	Out         io.Writer
	Timeout     time.Duration
}

func (l *Login) Login(ctx context.Context) error {
	g := oauth.Login{Store: l.Store, Provider: l.Provider, Client: l.Client.generic(), Addr: l.Addr, OpenBrowser: l.OpenBrowser, Out: l.Out, Timeout: l.Timeout}
	return g.Login(ctx)
}
