// Package ports declares the boundaries between the dictation core and the
// outside world. Adapters implement them; mocks live in internal/mocks/ports.
package ports

import (
	"context"

	"bnema.dev/nefervox/internal/domain"
)

// Recorder starts microphone captures.
type Recorder interface {
	Start(ctx context.Context) (Recording, error)
}

// Recording is one running capture. Its methods are safe concurrently.
type Recording interface {
	// Level is the current input level in [0, 1].
	Level() float64
	// Stop ends the capture and returns the audio.
	Stop() (domain.Audio, error)
	// Cancel ends the capture and discards the audio.
	Cancel()
	// Done closes when the capture ended on its own (error or time limit) or
	// after Stop or Cancel.
	Done() <-chan struct{}
}

// Transcriber turns speech into text. Each speech-to-text provider is one
// adapter behind this port.
type Transcriber interface {
	Transcribe(ctx context.Context, audio domain.Audio, language string) (string, error)
}

// TextSink delivers the transcript, for example by typing it into the
// focused text input.
type TextSink interface {
	Insert(ctx context.Context, text string) error
}

// Overlay shows the dictation state on screen.
type Overlay interface {
	Show(v domain.View)
	// Close hides the overlay and frees it.
	Close() error
}

// CredentialSource supplies a fresh token, refreshing it when needed.
type CredentialSource interface {
	Credential(ctx context.Context) (domain.Credential, error)
}

// CredentialStore persists provider credentials. Get returns
// domain.ErrNotLoggedIn when the provider has none.
type CredentialStore interface {
	Get(provider string) (domain.StoredCredential, error)
	Put(provider string, c domain.StoredCredential) error
	Delete(provider string) error
}

// Authenticator runs a provider's interactive login and stores the result.
type Authenticator interface {
	Login(ctx context.Context) error
}

// FocusWatcher reports focus changes away from the window focused when Watch starts.
type FocusWatcher interface {
	Watch(ctx context.Context) (FocusWatch, error)
}

// FocusWatch is one running focus observation.
type FocusWatch interface {
	// Changed closes when the focused window is no longer the one focused at Watch.
	Changed() <-chan struct{}
	Close() error
}
