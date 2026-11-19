// Package domain holds the dictation types shared by the core, the ports and
// the adapters. It has no dependencies.
package domain

import (
	"errors"
	"strings"
	"time"
)

// ErrCanceled reports a dictation the user canceled.
var ErrCanceled = errors.New("dictation canceled")

// ErrNoSpeech reports a transcript without text.
var ErrNoSpeech = errors.New("no speech recognized")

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
}

// Command is a request from another process (the second key press).
type Command uint8

const (
	CommandToggle Command = iota + 1
	CommandCancel
)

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
