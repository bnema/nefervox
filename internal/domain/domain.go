// Package domain holds the dictation types shared by the core, the ports and
// the adapters. It has no dependencies.
package domain

import (
	"errors"
	"fmt"
	"strings"
	"time"
)

// ErrCanceled reports a dictation the user canceled.
var ErrCanceled = errors.New("dictation canceled")

// ErrNoSpeech reports a transcript without text.
var ErrNoSpeech = errors.New("no speech recognized")

// ErrCommandUnavailable reports that commands cannot be executed yet.
var ErrCommandUnavailable = errors.New("commands are not available yet")

// The capture format is signed 16-bit little-endian mono PCM. Both the raw
// PCM reader and the WAV returned by a recording use this format.
const (
	// SampleRate is the capture sample rate in Hz.
	SampleRate = 24000
	// BytesPerSecond is the capture byte rate (two bytes per sample).
	BytesPerSecond = SampleRate * 2
)

// Audio is a finished recording, held in memory.
type Audio struct {
	Data     []byte
	Filename string
	MIMEType string
	Duration time.Duration
}

// Phase is what the overlay shows.
type Phase uint8

const (
	PhaseRecording Phase = iota + 1
	PhaseTranscribing
	PhaseDone
	PhaseError
)

// View is one overlay state. Level is polled while recording.
type View struct {
	Phase   Phase
	Message string
	Level   func() float64
	Started time.Time
	// Mode is the command mode shown on the pill. ModeNone shows no label.
	Mode CommandMode
}

// Command is a request from another process (the second key press).
type Command uint8

const (
	CommandToggle Command = iota + 1
	CommandCancel
	// CommandPress is a press of the command shortcut.
	CommandPress
)

// Press is a Command with the time the control server received it. Press
// classification uses At, not the time the press is consumed.
type Press struct {
	Cmd Command
	At  time.Time
}

// Normalize turns a transcript into one line: line breaks and tabs become
// spaces, so a terminal does not submit half a sentence.
func Normalize(text string) string {
	return strings.Join(strings.Fields(text), " ")
}

// ErrUnauthorized reports rejected or missing provider credentials.
var ErrUnauthorized = errors.New("unauthorized")

// Credential is a bearer token for a speech-to-text provider.
type Credential struct {
	AccessToken string
	// AccountID is the ChatGPT account, sent with ChatGPT requests.
	AccountID string
}

// ErrNotLoggedIn reports a provider without stored credentials.
var ErrNotLoggedIn = fmt.Errorf("%w: not logged in", ErrUnauthorized)

// OAuthToken is a stored OAuth 2 token set.
type OAuthToken struct {
	AccessToken  string    `json:"access_token"`
	RefreshToken string    `json:"refresh_token,omitempty"`
	Expiry       time.Time `json:"expiry,omitzero"`
	IDToken      string    `json:"id_token,omitempty"`
	AccountID    string    `json:"account_id,omitempty"`
}

// Expired reports whether the token is past expiry, with a one minute
// margin. A zero expiry never expires.
func (t OAuthToken) Expired(now time.Time) bool {
	return !t.Expiry.IsZero() && now.After(t.Expiry.Add(-time.Minute))
}

// StoredCredential is what a login saves for one provider: an API key or
// an OAuth token.
type StoredCredential struct {
	APIKey string      `json:"api_key,omitempty"`
	OAuth  *OAuthToken `json:"oauth,omitempty"`
}
