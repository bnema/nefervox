// Package ports declares the boundaries between the dictation core and the
// outside world. Adapters implement them; mocks live in internal/mocks/ports.
package ports

import (
	"context"
	"io"

	"bnema.dev/nefervox/internal/domain"
)

// Recorder starts microphone captures.
type Recorder interface {
	Start(ctx context.Context) (Recording, error)
}

// Recording is one running capture. Its methods are safe concurrently.
type Recording interface {
	// PCM returns a reader over the captured raw s16le mono audio at domain.SampleRate,
	// from the start of the capture. Each call returns an independent reader.
	// Reads block for new samples and return io.EOF once the capture has ended
	// (Stop, Cancel, error or time limit) and all data was read.
	// Cancel makes readers return io.EOF immediately, discarding unread audio.
	PCM() io.Reader
	// Level is the current input level in [0, 1].
	Level() float64
	// Stop ends the capture and returns the audio as a WAV in the same format.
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

// StreamTranscriber transcribes audio while it is captured. update gets the whole
// text so far, called from one goroutine, in order; text before a server
// endpoint never changes.
type StreamTranscriber interface {
	Stream(ctx context.Context, pcm io.Reader, language string, update func(text string)) (string, error)
}

// TextSink delivers the transcript, for example by typing it into the
// focused text input.
type TextSink interface {
	Insert(ctx context.Context, text string) error
}

// LiveSink types a dictation while it is transcribed.
type LiveSink interface {
	Open(ctx context.Context) (LiveText, error)
}

// LiveText is the text typed so far by one dictation. It only ever deletes
// what it typed itself.
// A Set stopped by ctx leaves the text usable; after any other Set error only
// Typed and Close may be used.
type LiveText interface {
	// Set backspaces to the common prefix with text and types the rest.
	Set(ctx context.Context, text string) error
	// Typed is what was typed and not deleted, exact after a failed Set.
	Typed() string
	Close() error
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

// ModeStore persists the command mode between sessions. Load returns the
// stored mode, or domain.ModeDesktop when none was saved.
type ModeStore interface {
	Load() (domain.CommandMode, error)
	Save(domain.CommandMode) error
}

// CommandSink receives the transcript of a command session. It is the only
// output of a command session.
type CommandSink interface {
	Submit(ctx context.Context, mode domain.CommandMode, text string) error
}
