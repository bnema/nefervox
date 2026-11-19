package chatgptoauth

import (
	"context"
	"errors"
	"fmt"
	"sync"

	"bnema.dev/nefervox/internal/domain"
	"bnema.dev/nefervox/internal/ports"
)

// Source implements ports.CredentialSource from the stored login,
// refreshing and saving it when expired.
type Source struct {
	Store    ports.CredentialStore
	Provider string
	Client   Client
	// Fallback serves when no login is stored (zut's login, for example).
	Fallback ports.CredentialSource
	mu       sync.Mutex
}

var _ ports.CredentialSource = (*Source)(nil)

// LoggedIn reports, without network, whether a login is stored. The
// fallback is not checked.
func (s *Source) LoggedIn() error {
	c, err := s.Store.Get(s.Provider)
	if errors.Is(err, domain.ErrNotLoggedIn) || err == nil && c.OAuth == nil {
		return fmt.Errorf("%w: run nefervox login %s", domain.ErrNotLoggedIn, s.Provider)
	}
	return err
}

// Credential returns a usable token.
func (s *Source) Credential(ctx context.Context) (domain.Credential, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	c, err := s.Store.Get(s.Provider)
	if errors.Is(err, domain.ErrNotLoggedIn) || err == nil && c.OAuth == nil {
		notLoggedIn := fmt.Errorf("%w: run nefervox login %s", domain.ErrNotLoggedIn, s.Provider)
		if s.Fallback == nil {
			return domain.Credential{}, notLoggedIn
		}
		c, err := s.Fallback.Credential(ctx)
		if errors.Is(err, domain.ErrUnauthorized) {
			return domain.Credential{}, notLoggedIn
		}
		return c, err
	}
	if err != nil {
		return domain.Credential{}, err
	}
	tok := *c.OAuth
	if tok.Expired(s.Client.now()) && tok.RefreshToken != "" {
		next, err := s.Client.Refresh(ctx, tok)
		if err != nil {
			// The stale token gets a 401, which asks for a new login.
			return domain.Credential{AccessToken: tok.AccessToken, AccountID: tok.AccountID}, nil
		}
		// OpenAI rotates refresh tokens: an unsaved one ends the login.
		if err := s.Store.Put(s.Provider, domain.StoredCredential{OAuth: &next}); err != nil {
			return domain.Credential{}, fmt.Errorf("save refreshed token: %w", err)
		}
		tok = next
	}
	return domain.Credential{AccessToken: tok.AccessToken, AccountID: tok.AccountID}, nil
}
