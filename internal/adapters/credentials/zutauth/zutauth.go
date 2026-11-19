// Package zutauth reads the ChatGPT login that zut stores in auth.json and
// refreshes it. The refreshed token is written back to the same file, since
// OpenAI rotates refresh tokens: zut keeps working after nefervox refreshed.
package zutauth

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"sync"
	"time"

	"bnema.dev/nefervox/internal/adapters/credentials/atomicfile"
	"bnema.dev/nefervox/internal/adapters/credentials/chatgptoauth"
	"bnema.dev/nefervox/internal/domain"
	"bnema.dev/nefervox/internal/ports"
)

// ErrNoLogin means auth.json has no ChatGPT login.
var ErrNoLogin = fmt.Errorf("%w: no ChatGPT login, run zut then /login openai", domain.ErrUnauthorized)

// token is the openai.oauth object of auth.json.
type token struct {
	AccessToken  string    `json:"access_token"`
	RefreshToken string    `json:"refresh_token,omitempty"`
	TokenType    string    `json:"token_type,omitempty"`
	Expiry       time.Time `json:"expiry,omitempty"`
	Scope        string    `json:"scope,omitempty"`
	ClientID     string    `json:"client_id,omitempty"`
	IDToken      string    `json:"id_token,omitempty"`
	AccountID    string    `json:"account_id,omitempty"`
}

func (t *token) expired(now time.Time) bool {
	return domain.OAuthToken{Expiry: t.Expiry}.Expired(now)
}

// Source implements ports.CredentialSource.
type Source struct {
	Path     string
	TokenURL string
	Client   *http.Client
	Now      func() time.Time
	mu       sync.Mutex
}

var _ ports.CredentialSource = (*Source)(nil)

// New uses zut's default auth.json location.
func New() *Source { return &Source{Path: DefaultPath()} }

// DefaultPath mirrors zut: $ZUT_HOME, $XDG_STATE_HOME/zut, ~/.local/state/zut.
func DefaultPath() string {
	if v := os.Getenv("ZUT_HOME"); v != "" {
		return filepath.Join(v, "auth.json")
	}
	if v := os.Getenv("XDG_STATE_HOME"); v != "" {
		return filepath.Join(v, "zut", "auth.json")
	}
	home, _ := os.UserHomeDir()
	return filepath.Join(home, ".local", "state", "zut", "auth.json")
}

// Credential returns the access token, refreshed when expired. A failed
// refresh returns the stale token: the provider's 401 then reports it.
func (s *Source) Credential(ctx context.Context) (domain.Credential, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	_, tok, err := s.load()
	if err != nil {
		return domain.Credential{}, err
	}
	if tok.expired(s.now()) && tok.RefreshToken != "" {
		next, err := s.refresh(ctx, tok)
		if err != nil {
			return domain.Credential{AccessToken: tok.AccessToken, AccountID: tok.AccountID}, nil
		}
		// OpenAI rotates refresh tokens: an unsaved one would log zut out.
		if err := s.save(next); err != nil {
			return domain.Credential{}, fmt.Errorf("save refreshed token to %s: %w", s.Path, err)
		}
		tok = next
	}
	return domain.Credential{AccessToken: tok.AccessToken, AccountID: tok.AccountID}, nil
}

// LoggedIn reports, without network, whether zut has a ChatGPT login.
func (s *Source) LoggedIn() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	_, _, err := s.load()
	return err
}

func (s *Source) now() time.Time {
	if s.Now != nil {
		return s.Now()
	}
	return time.Now()
}

// load returns the whole document, so save keeps every other field.
func (s *Source) load() (map[string]json.RawMessage, *token, error) {
	data, err := os.ReadFile(s.Path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil, ErrNoLogin
	}
	if err != nil {
		return nil, nil, err
	}
	var doc map[string]json.RawMessage
	if err := json.Unmarshal(data, &doc); err != nil {
		return nil, nil, fmt.Errorf("parse %s: %w", s.Path, err)
	}
	var openai struct {
		OAuth *token `json:"oauth"`
	}
	if raw, ok := doc["openai"]; ok {
		if err := json.Unmarshal(raw, &openai); err != nil {
			return nil, nil, fmt.Errorf("parse %s: %w", s.Path, err)
		}
	}
	if openai.OAuth == nil || openai.OAuth.AccessToken == "" {
		return nil, nil, ErrNoLogin
	}
	return doc, openai.OAuth, nil
}

// save re-reads the file, so changes zut made during the refresh are kept,
// replaces only openai.oauth and writes the file atomically (0600).
func (s *Source) save(tok *token) error {
	doc, _, err := s.load()
	if err != nil {
		return err
	}
	var openai map[string]json.RawMessage
	if err := json.Unmarshal(doc["openai"], &openai); err != nil {
		return err
	}
	raw, err := json.Marshal(tok)
	if err != nil {
		return err
	}
	openai["oauth"] = raw
	if doc["openai"], err = json.Marshal(openai); err != nil {
		return err
	}
	out, err := json.MarshalIndent(doc, "", "  ")
	if err != nil {
		return err
	}
	return atomicfile.Write(s.Path, out)
}

// refresh renews tok with the shared ChatGPT OAuth client and keeps zut's
// extra fields.
func (s *Source) refresh(ctx context.Context, old *token) (*token, error) {
	c := chatgptoauth.Client{TokenURL: s.TokenURL, HTTP: s.Client, Now: s.Now}
	next, err := c.Refresh(ctx, domain.OAuthToken{
		AccessToken: old.AccessToken, RefreshToken: old.RefreshToken, Expiry: old.Expiry,
		IDToken: old.IDToken, AccountID: old.AccountID,
	})
	if err != nil {
		return nil, err
	}
	return &token{
		AccessToken: next.AccessToken, RefreshToken: next.RefreshToken, TokenType: old.TokenType,
		Expiry: next.Expiry, Scope: old.Scope, ClientID: old.ClientID, IDToken: next.IDToken, AccountID: next.AccountID,
	}, nil
}
