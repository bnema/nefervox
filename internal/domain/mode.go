package domain

import (
	"errors"
	"time"
)

// DefaultCommandWindow is the longest gap between two presses that still
// counts as a mode toggle.
const DefaultCommandWindow = 400 * time.Millisecond

// DefaultCommandMode is the mode of a first run, and the fallback when the
// saved mode cannot be read.
const DefaultCommandMode = ModeDesktop

// CommandMode is the mode of a command session. The zero value, ModeNone,
// means dictation.
type CommandMode uint8

const (
	ModeNone CommandMode = iota
	ModeDesktop
	ModeHeadless
)

// Toggle returns the other command mode. ModeNone is unchanged.
func (m CommandMode) Toggle() CommandMode {
	switch m {
	case ModeDesktop:
		return ModeHeadless
	case ModeHeadless:
		return ModeDesktop
	}
	return m
}

// String returns the name stored in the mode file.
func (m CommandMode) String() string {
	switch m {
	case ModeDesktop:
		return "desktop"
	case ModeHeadless:
		return "headless"
	}
	return "none"
}

// ParseCommandMode parses "desktop" or "headless".
func ParseCommandMode(s string) (CommandMode, error) {
	switch s {
	case "desktop":
		return ModeDesktop, nil
	case "headless":
		return ModeHeadless, nil
	}
	// The input is not echoed: it may come from a file.
	return ModeNone, errors.New("unknown command mode")
}

// PressKind is how a press was classified.
type PressKind uint8

const (
	// PressIgnored is a press after the finish.
	PressIgnored PressKind = iota
	// PressToggled is a press that switched the mode.
	PressToggled
	// PressFinish is the press that ends the session.
	PressFinish
)

// PressResult is the outcome of one press. Mode is the mode after the press.
type PressResult struct {
	Kind PressKind
	Mode CommandMode
}

// PressCycle classifies the presses of one command session. The start press
// is the session start. Each later press within the window of the previous
// accepted press toggles the mode; the first press after a longer gap
// finishes the session. It is a pure function of press times and needs no
// timer. It is not safe for concurrent use.
type PressCycle struct {
	mode     CommandMode
	last     time.Time
	window   time.Duration
	finished bool
}

// NewPressCycle starts a cycle in mode at the start press. A window of zero
// or less uses DefaultCommandWindow.
func NewPressCycle(mode CommandMode, start time.Time, window time.Duration) *PressCycle {
	if window <= 0 {
		window = DefaultCommandWindow
	}
	return &PressCycle{mode: mode, last: start, window: window}
}

// Mode returns the current mode.
func (c *PressCycle) Mode() CommandMode { return c.mode }

// Press classifies a press at the given time.
func (c *PressCycle) Press(at time.Time) PressResult {
	if c.finished {
		return PressResult{Kind: PressIgnored, Mode: c.mode}
	}
	if at.Sub(c.last) <= c.window {
		c.mode = c.mode.Toggle()
		c.last = at
		return PressResult{Kind: PressToggled, Mode: c.mode}
	}
	c.finished = true
	return PressResult{Kind: PressFinish, Mode: c.mode}
}
