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
func (l *Login) Login(ctx context.Context) error {
	if l.Hint != "" {
		fmt.Fprintln(l.Out, l.Hint)
	}
	fmt.Fprintf(l.Out, "API key for %s: ", l.Provider)
	key, err := read(ctx, l.In)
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

// read returns one line; on a terminal it reads without echo. ctx ends the
// wait (Ctrl-C) and restores the terminal.
func read(ctx context.Context, in io.Reader) (string, error) {
	readLine := func() (string, error) {
		line, err := bufio.NewReader(in).ReadString('\n')
		if errors.Is(err, io.EOF) && line != "" {
			err = nil
		}
		return line, err
	}
	restore := func() {}
	if f, ok := in.(*os.File); ok && term.IsTerminal(int(f.Fd())) {
		fd := int(f.Fd())
		st, err := term.GetState(fd)
		if err != nil {
			return "", err
		}
		restore = func() { _ = term.Restore(fd, st) }
		readLine = func() (string, error) {
			b, err := term.ReadPassword(fd)
			return string(b), err
		}
	}
	type result struct {
		line string
		err  error
	}
	done := make(chan result, 1)
	go func() {
		line, err := readLine()
		done <- result{line, err}
	}()
	select {
	case r := <-done:
		return r.line, r.err
	case <-ctx.Done():
		restore()
		return "", ctx.Err()
	}
}
