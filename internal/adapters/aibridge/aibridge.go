// Package aibridge adapts bnema.dev/libnefer/ai to the nefervox ports. It
// converts types and maps ai errors to domain errors; it holds no provider
// logic.
package aibridge

import (
	"context"
	"errors"
	"io"
	"net/http"
	"os"
	"path/filepath"

	"bnema.dev/libnefer/ai"
	"bnema.dev/libnefer/ai/credentials/anthropicoauth"
	"bnema.dev/libnefer/ai/credentials/chatgptoauth"
	"bnema.dev/libnefer/ai/credentials/filestore"
	"bnema.dev/libnefer/ai/credentials/oauth"

	"bnema.dev/nefervox/internal/domain"
	"bnema.dev/nefervox/internal/ports"
)

// AppName is passed to the ai login options: it is shown in the browser page
// and in login hints.
const AppName = "nefervox"

// nefervox provider names as stored in auth.json and used on the command line.
const (
	providerAnthropic = "anthropic"
)

var (
	_ ports.Transcriber       = (*Transcriber)(nil)
	_ ports.StreamTranscriber = (*StreamTranscriber)(nil)
	_ ports.CredentialSource  = (*CredentialSource)(nil)
	_ ports.CredentialStore   = (*CredentialStore)(nil)
	_ ports.Authenticator     = (*Authenticator)(nil)
)

// mappedError keeps the ai error text and matches both the ai cause and the
// domain sentinel with errors.Is.
type mappedError struct {
	domain error
	cause  error
}

func (e *mappedError) Error() string   { return e.cause.Error() }
func (e *mappedError) Unwrap() []error { return []error{e.domain, e.cause} }

// MapError turns an ai error into one that also matches the domain sentinel:
//
//	ai.ErrNotLoggedIn                 -> domain.ErrNotLoggedIn (an ErrUnauthorized)
//	ai.ErrLoginExpired                -> domain.ErrUnauthorized
//	*ai.HTTPError with 401 or 403     -> domain.ErrUnauthorized
//
// Other errors (other HTTP statuses, ai.ErrUnsupported, ai.ErrIncomplete,
// *ai.StreamError, context errors) have no domain counterpart and pass
// through unchanged. nil stays nil.
func MapError(err error) error {
	if err == nil {
		return nil
	}
	if errors.Is(err, domain.ErrUnauthorized) {
		return err
	}
	var he *ai.HTTPError
	switch {
	case errors.Is(err, ai.ErrNotLoggedIn):
		return &mappedError{domain.ErrNotLoggedIn, err}
	case errors.Is(err, ai.ErrLoginExpired):
		return &mappedError{domain.ErrUnauthorized, err}
	case errors.As(err, &he) && (he.Status == http.StatusUnauthorized || he.Status == http.StatusForbidden):
		return &mappedError{domain.ErrUnauthorized, err}
	}
	return err
}

// Audio converts a recording to the ai type.
func Audio(a domain.Audio) ai.Audio {
	return ai.Audio{Data: a.Data, Filename: a.Filename, MIMEType: a.MIMEType, Duration: a.Duration}
}

// Transcriber implements ports.Transcriber over an ai.Transcriber.
type Transcriber struct{ Inner ai.Transcriber }

func (t *Transcriber) Transcribe(ctx context.Context, audio domain.Audio, language string) (string, error) {
	text, err := t.Inner.Transcribe(ctx, Audio(audio), language)
	return text, MapError(err)
}

// StreamTranscriber implements ports.StreamTranscriber over an ai.StreamTranscriber.
type StreamTranscriber struct{ Inner ai.StreamTranscriber }

func (t *StreamTranscriber) Stream(ctx context.Context, pcm io.Reader, language string, update func(text string)) (string, error) {
	text, err := t.Inner.Stream(ctx, pcm, language, update)
	return text, MapError(err)
}

// CredentialSource implements ports.CredentialSource over an ai.CredentialSource.
type CredentialSource struct{ Inner ai.CredentialSource }

func (s *CredentialSource) Credential(ctx context.Context) (domain.Credential, error) {
	c, err := s.Inner.Credential(ctx)
	if err != nil {
		return domain.Credential{}, MapError(err)
	}
	return domain.Credential{AccessToken: c.AccessToken, AccountID: c.AccountID}, nil
}

// Authenticator implements ports.Authenticator over an ai.Authenticator.
type Authenticator struct{ Inner ai.Authenticator }

func (a *Authenticator) Login(ctx context.Context) error { return MapError(a.Inner.Login(ctx)) }

// AIProvider maps a nefervox provider name to an ai.Provider. "anthropic"
// is ai.Claude; any other name (including "chatgpt" and "openai") is kept.
func AIProvider(name string) ai.Provider {
	if name == providerAnthropic {
		return ai.Claude
	}
	return ai.Provider(name)
}

// CredentialStore implements ports.CredentialStore over an ai.CredentialStore.
type CredentialStore struct{ Inner ai.CredentialStore }

func (s *CredentialStore) Get(provider string) (domain.StoredCredential, error) {
	c, err := s.Inner.Get(AIProvider(provider))
	if err != nil {
		return domain.StoredCredential{}, MapError(err)
	}
	return fromStored(c), nil
}

func (s *CredentialStore) Put(provider string, c domain.StoredCredential) error {
	return MapError(s.Inner.Put(AIProvider(provider), toStored(c)))
}

func (s *CredentialStore) Delete(provider string) error {
	return MapError(s.Inner.Delete(AIProvider(provider)))
}

func toStored(c domain.StoredCredential) ai.StoredCredential {
	out := ai.StoredCredential{APIKey: c.APIKey}
	if c.OAuth != nil {
		t := ai.OAuthToken(*c.OAuth)
		out.OAuth = &t
	}
	return out
}

func fromStored(c ai.StoredCredential) domain.StoredCredential {
	out := domain.StoredCredential{APIKey: c.APIKey}
	if c.OAuth != nil {
		t := domain.OAuthToken(*c.OAuth)
		out.OAuth = &t
	}
	return out
}

// DefaultPath is $XDG_STATE_HOME/nefervox/auth.json, the path nefervox has
// always used (a relative XDG_STATE_HOME is kept, unlike filestore.DefaultPath).
func DefaultPath() string {
	dir := os.Getenv("XDG_STATE_HOME")
	if dir == "" {
		home, _ := os.UserHomeDir()
		dir = filepath.Join(home, ".local", "state")
	}
	return filepath.Join(dir, "nefervox", "auth.json")
}

// NewFileStore is the auth.json store at path, in ai terms. Wrap it in a
// CredentialStore for the ports.
func NewFileStore(path string) *filestore.Store { return filestore.New(path) }

// ErrUnknownProvider reports a provider without OAuth settings.
var ErrUnknownProvider = errors.New("no oauth settings for provider")

func oauthClient(p ai.Provider) (oauth.Client, error) {
	switch p {
	case ai.Claude:
		return oauth.Client{Provider: anthropicoauth.Provider}, nil
	case ai.ChatGPT:
		return oauth.Client{Provider: chatgptoauth.Provider}, nil
	}
	return oauth.Client{}, ErrUnknownProvider
}

// NewSource builds the OAuth credential source of ai.Claude or ai.ChatGPT.
// Share one per provider and store.
func NewSource(store ai.CredentialStore, p ai.Provider) (*oauth.Source, error) {
	c, err := oauthClient(p)
	if err != nil {
		return nil, err
	}
	return &oauth.Source{Store: store, Provider: p, Client: c, AppName: AppName}, nil
}

// NewLogin builds the browser login of ai.Claude or ai.ChatGPT.
func NewLogin(store ai.CredentialStore, p ai.Provider, openBrowser func(url string) error, out io.Writer) (*oauth.Login, error) {
	c, err := oauthClient(p)
	if err != nil {
		return nil, err
	}
	return &oauth.Login{Store: store, Provider: p, Client: c, OpenBrowser: openBrowser, Out: out, AppName: AppName}, nil
}
