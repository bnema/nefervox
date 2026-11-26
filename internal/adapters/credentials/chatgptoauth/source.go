package chatgptoauth

import (
	"context"
	"sync"

	"bnema.dev/nefervox/internal/adapters/credentials/oauth"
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

func (s *Source) generic() *oauth.Source {
	return &oauth.Source{Store: s.Store, Provider: s.Provider, Client: s.Client.generic(), Fallback: s.Fallback}
}
func (s *Source) LoggedIn() error { return s.generic().LoggedIn() }
func (s *Source) Credential(ctx context.Context) (domain.Credential, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.generic().Credential(ctx)
}
