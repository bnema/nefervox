// Package modestate keeps the command mode in
// $XDG_STATE_HOME/nefervox/command-mode, readable by the user only.
package modestate

import (
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	"bnema.dev/nefervox/internal/adapters/atomicfile"
	"bnema.dev/nefervox/internal/domain"
	"bnema.dev/nefervox/internal/ports"
)

// Store implements ports.ModeStore.
type Store struct {
	Path string
}

var _ ports.ModeStore = (*Store)(nil)

// maxFile bounds the mode file: "headless\n" is 9 bytes.
const maxFile = 32

// New uses DefaultPath.
func New() (*Store, error) {
	p, err := DefaultPath()
	if err != nil {
		return nil, err
	}
	return &Store{Path: p}, nil
}

// DefaultPath is $XDG_STATE_HOME/nefervox/command-mode. XDG_STATE_HOME counts
// only when absolute, as the XDG spec requires; otherwise the path is under
// $HOME/.local/state, and HOME must be absolute too. With neither, there is
// no safe place to write and it returns an error.
func DefaultPath() (string, error) {
	dir := os.Getenv("XDG_STATE_HOME")
	if !filepath.IsAbs(dir) {
		home := os.Getenv("HOME")
		if !filepath.IsAbs(home) {
			return "", errors.New("command mode path: neither an absolute XDG_STATE_HOME nor an absolute HOME is set")
		}
		dir = filepath.Join(home, ".local", "state")
	}
	return filepath.Join(dir, "nefervox", "command-mode"), nil
}

// Load returns the saved mode. A missing file is the first run:
// domain.DefaultCommandMode and no error. Unreadable, oversize or
// unrecognized content also gives the default, with an error for the caller
// to log. The error never contains the file content.
func (s *Store) Load() (domain.CommandMode, error) {
	f, err := os.Open(s.Path)
	if errors.Is(err, fs.ErrNotExist) {
		return domain.DefaultCommandMode, nil
	}
	if err != nil {
		return domain.DefaultCommandMode, fmt.Errorf("read command mode: %w", err)
	}
	defer f.Close()
	data, err := io.ReadAll(io.LimitReader(f, maxFile+1))
	if err != nil {
		return domain.DefaultCommandMode, fmt.Errorf("read command mode %s: %w", s.Path, err)
	}
	if len(data) > maxFile {
		return domain.DefaultCommandMode, fmt.Errorf("read command mode %s: file longer than %d bytes", s.Path, maxFile)
	}
	mode, err := domain.ParseCommandMode(strings.TrimSpace(string(data)))
	if err != nil {
		// Never the content: only its path and size.
		return domain.DefaultCommandMode, fmt.Errorf("read command mode %s (%d bytes): %w", s.Path, len(data), err)
	}
	return mode, nil
}

// Save writes the mode atomically.
func (s *Store) Save(mode domain.CommandMode) error {
	if mode != domain.ModeDesktop && mode != domain.ModeHeadless {
		return fmt.Errorf("save command mode: invalid mode %v", mode)
	}
	if err := atomicfile.Write(s.Path, []byte(mode.String()+"\n")); err != nil {
		return fmt.Errorf("save command mode: %w", err)
	}
	return nil
}
