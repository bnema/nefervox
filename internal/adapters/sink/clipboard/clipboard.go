// Package clipboard copies text with wl-copy.
package clipboard

import (
	"context"
	"fmt"
	"os/exec"
	"strings"

	"bnema.dev/nefervox/internal/ports"
)

// Sink implements ports.TextSink.
type Sink struct{}

var _ ports.TextSink = Sink{}

// Insert puts text on the clipboard.
func (Sink) Insert(ctx context.Context, text string) error {
	cmd := exec.CommandContext(ctx, "wl-copy", "--type", "text/plain;charset=utf-8")
	cmd.Stdin = strings.NewReader(text)
	// wl-copy forks a server that keeps no pipe of ours open.
	if out, err := cmd.CombinedOutput(); err != nil {
		return fmt.Errorf("wl-copy: %w: %s", err, strings.TrimSpace(string(out)))
	}
	return nil
}
