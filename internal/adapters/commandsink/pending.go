// Package commandsink holds the outputs of a command session.
package commandsink

import (
	"context"
	"log/slog"

	"bnema.dev/nefervox/internal/domain"
	"bnema.dev/nefervox/internal/ports"
)

// Pending is the placeholder command sink: commands cannot be executed yet.
// It logs the mode and the transcript length, never the text, and returns
// domain.ErrCommandUnavailable. Nothing is typed or copied.
type Pending struct {
	Log *slog.Logger
}

var _ ports.CommandSink = Pending{}

// Submit reports that commands are unavailable.
func (p Pending) Submit(ctx context.Context, mode domain.CommandMode, text string) (domain.CommandResult, error) {
	log := p.Log
	if log == nil {
		log = slog.Default()
	}
	log.InfoContext(ctx, "command not executed",
		"mode", mode.String(), "transcript_runes", len([]rune(text)))
	return domain.CommandResult{}, domain.ErrCommandUnavailable
}
