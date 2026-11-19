// Package apikey logs in by asking for an API key and storing it.
package apikey

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"

	"golang.org/x/term"

	"bnema.dev/nefervox/internal/domain"
	"bnema.dev/nefervox/internal/ports"
)

// Login implements ports.Authenticator.
type Login struct {
	Store    ports.CredentialStore
	Provider string
	// Hint tells where to create a key.
	Hint string
	In   io.Reader // a terminal reads without echo
	Out  io.Writer
}

var _ ports.Authenticator = (*Login)(nil)

// Login reads one key and stores it.
func (l *Login) Login(context.Context) error {
	if l.Hint != "" {
		fmt.Fprintln(l.Out, l.Hint)
	}
	fmt.Fprintf(l.Out, "API key for %s: ", l.Provider)
	key, err := read(l.In)
	fmt.Fprintln(l.Out)
	if err != nil {
		return fmt.Errorf("read key: %w", err)
	}
	key = strings.TrimSpace(key)
	if key == "" {
		return errors.New("empty key")
	}
	if err := l.Store.Put(l.Provider, domain.StoredCredential{APIKey: key}); err != nil {
		return fmt.Errorf("save key: %w", err)
	}
	fmt.Fprintln(l.Out, "Saved.")
	return nil
}

func read(in io.Reader) (string, error) {
	if f, ok := in.(*os.File); ok && term.IsTerminal(int(f.Fd())) {
		b, err := term.ReadPassword(int(f.Fd()))
		return string(b), err
	}
	line, err := bufio.NewReader(in).ReadString('\n')
	if errors.Is(err, io.EOF) && line != "" {
		err = nil
	}
	return line, err
}
