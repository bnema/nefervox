// Package modestate keeps the command mode in
// $XDG_STATE_HOME/nefervox/command-mode, readable by the user only.
package modestate

import (
	"errors"
	"fmt"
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

// New uses DefaultPath.
func New() *Store { return &Store{Path: DefaultPath()} }

// DefaultPath is $XDG_STATE_HOME/nefervox/command-mode.
func DefaultPath() string {
	dir := os.Getenv("XDG_STATE_HOME")
	if dir == "" {
		home, _ := os.UserHomeDir()
		dir = filepath.Join(home, ".local", "state")
	}
	return filepath.Join(dir, "nefervox", "command-mode")
}

// Load returns the saved mode. A missing file is the first run: ModeDesktop
// and no error. Unreadable or unrecognized content also gives ModeDesktop,
// with an error for the caller to log.
func (s *Store) Load() (domain.CommandMode, error) {
	data, err := os.ReadFile(s.Path)
	if errors.Is(err, fs.ErrNotExist) {
		return domain.ModeDesktop, nil
	}
	if err != nil {
		return domain.ModeDesktop, fmt.Errorf("read command mode: %w", err)
	}
	mode, err := domain.ParseCommandMode(strings.TrimSpace(string(data)))
	if err != nil {
		return domain.ModeDesktop, fmt.Errorf("read command mode %s: %w", s.Path, err)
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
