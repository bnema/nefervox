// Package ports declares the boundaries between the dictation core and the
// outside world. Adapters implement them; mocks live in internal/mocks/ports.
package ports

import (
	"context"
	"io"
	"time"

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
	// Drain begins shutdown after all queued views and visible messages expire.
	// The returned channel closes when drained or when the overlay exits.
	Drain() <-chan struct{}
	// Reporting reports whether a command report is visible.
	Reporting() bool
	// Close hides the overlay and frees it.
	Close() error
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
	Submit(ctx context.Context, mode domain.CommandMode, text string) (domain.CommandResult, error)
}

// Planner asks a chat model for actions. Check and Begin make no network call.
type Planner interface {
	// Check reports a provider without tool calls (wraps domain.ErrCapabilityMissing) or without a usable login; vision says whether images are supported.
	Check() (vision bool, err error)
	Begin(req domain.PlanRequest) PlanConversation
}

// PlanConversation is one command's conversation, used from one goroutine.
type PlanConversation interface {
	// Turn sends the queued tool results and streams one model turn. act runs on
	// the calling goroutine for every complete tool call, in order, as soon as it is
	// assembled; its result is queued for the next Turn. calls is the number of calls
	// passed to act. When err != nil and calls == 0, the queued results stay queued
	// and Turn may be called again. Transient provider errors wrap domain.ErrModelTransient.
	Turn(ctx context.Context, act func(domain.ToolCall) domain.ToolResult) (calls int, err error)
}

// Executors provides the tools and opens a command executor for one mode.
type Executors interface {
	Tools() domain.ToolSet
	// Check verifies local prerequisites without connecting or starting anything.
	Check() error
	Open(ctx context.Context, vision bool) (Executor, error)
}

// Executor runs actions for one command.
type Executor interface {
	Brief() string
	// Vision reports whether Run can return images. false withholds look;
	// the agent ANDs it with the planner's vision.
	Vision() bool
	// Run may return tool errors wrapping domain.ErrActionFailed or
	// domain.ErrActionUncertain; other errors abort the command.
	Run(ctx context.Context, a domain.Action) (domain.ToolResult, error)
	// Prompt returns the confirmation text for an action.
	Prompt(a domain.Action) string
	// Authorize reports any additional approval needed before Run.
	Authorize(a domain.Action) (prompt string, need bool)
	// Granted records approval obtained for the action.
	Granted(a domain.Action)
	// Lost closes when the guard trips. A nil channel never signals loss.
	Lost() <-chan struct{}
	// LossErr returns the guard error after Lost closes, or nil before.
	LossErr() error
	// Pause tells the guard that the user is about to answer a confirmation:
	// their input is expected until Resume.
	Pause()
	// Resume ends a Pause.
	Resume()
	// Keep preserves the successful result and returns its artifact path, if any.
	Keep(ctx context.Context) (string, error)
	// Close is idempotent and clears the highlight unless Keep succeeded.
	Close() error
}

// Confirmer asks the user to approve an action.
type Confirmer interface {
	Confirm(ctx context.Context, req domain.ConfirmRequest) (bool, error)
}

// SessionStore opens and manages saved command sessions.
type SessionStore interface {
	// Open resumes the latest session for the same mode within gap and returns
	// its prior events, or opens a new session with no prior events.
	Open(now time.Time, mode domain.CommandMode, gap time.Duration) (SessionLog, []domain.SessionEvent, error)
	Recent(limit int) ([]domain.SessionInfo, error)
	Read(id string, maxRunes int) (string, error)
	Remove(id string) error
	Prune(now time.Time, retention time.Duration) (int, error)
}

// SessionLog appends events to one saved command session.
type SessionLog interface {
	ID() string
	Append(domain.SessionEvent) error
	Close() error
}

// Highlighter shows and clears a desktop highlight.
type Highlighter interface {
	Show(ctx context.Context, h domain.Highlight) error
	Clear() error
	// ClearAfter removes the highlight after d; a later Show or Clear
	// cancels the pending removal.
	ClearAfter(d time.Duration)
}

// LaunchExecutor exposes membership in the command catalog shown in Brief.
type LaunchExecutor interface {
	Executor
	HasApp(id string) bool
}
