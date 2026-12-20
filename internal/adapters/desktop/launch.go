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
	match := func(w winInfo) bool {
		_, existed := before.Window(w.ID)
		return !existed && entry.MatchesAppID(w.AppID, x.catalog)
	}
	result, err := x.gesture(before, 0, focusedID, func() (model, error) {
		if err := ctx.Err(); err != nil {
			return model{}, err
		}
		if err := x.guard.restrictGestureFocus(func(m model) bool {
			if current := focusOf(m); current.id == 0 || current == focusOf(before) {
				return true
			}
			w, ok := m.Focused()
			return ok && match(w)
		}); err != nil {
			return model{}, err
		}
		var err error
		pid, err = x.spawner.Spawn(entry, x.display)
		if err != nil {
			x.log.Debug().Err(err).Str("app_id", id).Msg("application spawn failed")
			return model{}, fmt.Errorf("%w: could not open %s", domain.ErrActionFailed, entry.Name)
		}
		if x.looker != nil {
			x.looker.previous = lastLook{}
		}
		x.guard.recordLook(focusState{})
		after, err := x.waitModelFor(ctx, launchTimeout, func(m model) (bool, error) {
			for _, w := range m.Windows {
				seen = seen || match(w)
			}
			if current := focusOf(m); current.id == 0 || current == focusOf(before) {
				return false, nil
			}
			if w, ok := m.Focused(); ok && match(w) {
				adopted = true
				return true, nil
			}
			x.guard.trip(domain.ErrFocusChanged)
			return false, domain.ErrFocusChanged
		})
		if errors.Is(err, domain.ErrActionUncertain) {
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
	if !adopted {
		status := "no new window appeared"
		if seen {
			status = "its window opened without focus"
		}
		return domain.ToolResult{Text: fmt.Sprintf("launched %s; %s, look again", entry.Name, status)}, nil
	}
	result.Text = fmt.Sprintf("launched %s; %s", entry.Name, result.Text)
	return result, nil
}
