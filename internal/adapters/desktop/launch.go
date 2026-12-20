package desktop

import (
	"context"
	"errors"
	"fmt"
	"time"

	"bnema.dev/nefervox/internal/domain"
)

const launchTimeout = 5 * time.Second

func (x *executor) launch(ctx context.Context, id string, before model) (domain.ToolResult, error) {
	entry := x.catalog[id]
	started := time.Now()
	pid := 0
	seen, adopted := false, false
	result, err := x.gesture(before, 0, focusedID, func() (model, error) {
		if err := ctx.Err(); err != nil {
			return model{}, err
		}
		var err error
		pid, err = x.spawner.Spawn(entry, x.display)
		if err != nil {
			x.log.Debug().Err(err).Str("app_id", id).Msg("application spawn failed")
			return model{}, fmt.Errorf("%w: could not open %s", domain.ErrActionFailed, entry.Name)
		}
		after, err := x.waitModelFor(ctx, launchTimeout, func(m model) (bool, error) {
			for _, w := range m.Windows {
				if _, existed := before.Window(w.ID); !existed {
					seen = true
					if w.ID == focusedID(m) {
						adopted = true
						return true, nil
					}
				}
			}
			return false, nil
		})
		if !seen && errors.Is(err, domain.ErrActionUncertain) {
			return before, nil
		}
		return after, err
	})
	if pid != 0 {
		x.log.Info().Str("app_id", id).Int("pid", pid).Bool("new_window_seen", seen).Bool("focus_adopted", adopted).Int64("elapsed_ms", time.Since(started).Milliseconds()).Msg("launched application")
	}
	if err != nil {
		return domain.ToolResult{}, err
	}
	if !seen {
		return domain.ToolResult{Text: fmt.Sprintf("launched %s; no new window appeared, look again", entry.Name)}, nil
	}
	result.Text = fmt.Sprintf("launched %s; %s", entry.Name, result.Text)
	return result, nil
}
