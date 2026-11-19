// Package filestore keeps provider credentials in
// $XDG_STATE_HOME/nefervox/auth.json, readable by the user only.
package filestore

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync"

	"bnema.dev/nefervox/internal/domain"
	"bnema.dev/nefervox/internal/ports"
)

// Store implements ports.CredentialStore.
type Store struct {
	Path string
	mu   sync.Mutex
}

var _ ports.CredentialStore = (*Store)(nil)

// New uses DefaultPath.
func New() *Store { return &Store{Path: DefaultPath()} }

// DefaultPath is $XDG_STATE_HOME/nefervox/auth.json.
func DefaultPath() string {
	dir := os.Getenv("XDG_STATE_HOME")
	if dir == "" {
		home, _ := os.UserHomeDir()
		dir = filepath.Join(home, ".local", "state")
	}
	return filepath.Join(dir, "nefervox", "auth.json")
}

// Get returns the provider's credential.
func (s *Store) Get(provider string) (domain.StoredCredential, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	all, err := s.read()
	if err != nil {
		return domain.StoredCredential{}, err
	}
	c, ok := all[provider]
	if !ok || c.APIKey == "" && (c.OAuth == nil || c.OAuth.AccessToken == "") {
		return domain.StoredCredential{}, domain.ErrNotLoggedIn
	}
	return c, nil
}

// Put replaces the provider's credential.
func (s *Store) Put(provider string, c domain.StoredCredential) error {
	return s.update(func(all map[string]domain.StoredCredential) { all[provider] = c })
}

// Delete removes the provider's credential.
func (s *Store) Delete(provider string) error {
	return s.update(func(all map[string]domain.StoredCredential) { delete(all, provider) })
}

// update re-reads the file under the lock, so concurrent changes to other
// providers are kept.
func (s *Store) update(f func(map[string]domain.StoredCredential)) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	all, err := s.read()
	if err != nil {
		return err
	}
	f(all)
	return s.write(all)
}

func (s *Store) read() (map[string]domain.StoredCredential, error) {
	all := map[string]domain.StoredCredential{}
	data, err := os.ReadFile(s.Path)
	if errors.Is(err, os.ErrNotExist) {
		return all, nil
	}
	if err != nil {
		return nil, err
	}
	if err := json.Unmarshal(data, &all); err != nil {
		return nil, fmt.Errorf("parse %s: %w", s.Path, err)
	}
	return all, nil
}

func (s *Store) write(all map[string]domain.StoredCredential) error {
	if err := os.MkdirAll(filepath.Dir(s.Path), 0o700); err != nil {
		return err
	}
	data, err := json.MarshalIndent(all, "", "  ")
	if err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(s.Path), ".auth-*.json")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name()) // no-op after the rename
	if err := tmp.Chmod(0o600); err != nil {
		tmp.Close()
		return err
	}
	if _, err := tmp.Write(data); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), s.Path)
}
