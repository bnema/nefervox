package desktop

import (
	"context"
	"errors"
	"fmt"
	"time"

	"bnema.dev/nefervox/internal/domain"
)

const actionTimeout = 2 * time.Second

// settleQuiet is how long focus and the shown workspaces must hold still
// before a gesture is complete. Under load the second half of a change followed
// the first by under 4 ms in 1500 gestures on NeferWL.
const settleQuiet = 50 * time.Millisecond

// errUnsettled ends a gesture whose requested change arrived but whose effects
// had not stopped: its focus is still the gesture's own, not an unexpected one.
var errUnsettled = errors.New("desktop still changing")

func (x *executor) Run(ctx context.Context, a domain.Action) (domain.ToolResult, error) {
	if a.Tool == domain.ToolLaunch {
		if err := x.takeLaunchGrant(a.App); err != nil {
			return domain.ToolResult{}, err
		}
	}
	if err := x.guard.check(); err != nil {
		return domain.ToolResult{}, err
	}
	m := x.client.Snapshot()
	switch a.Tool {
	case domain.ToolLaunch:
		return x.launch(ctx, a.App, m)
	case domain.ToolClick, domain.ToolScroll, domain.ToolTypeText, domain.ToolPressKey:
		if x.handMode == "off" {
			return domain.ToolResult{}, fmt.Errorf("%w: desktop hands are disabled", domain.ErrActionFailed)
		}
		return x.handAction(ctx, a)
	case domain.ToolLook:
		res, err := x.look(ctx, m.FocusedOutput())
		if err == nil {
			x.guard.recordLook(focusOf(m))
		}
		return res, err
	case domain.ToolZoom:
		if x.looker == nil {
			return domain.ToolResult{}, fmt.Errorf("%w: look first", domain.ErrActionFailed)
		}
		return x.looker.zoom(m.FocusedOutput(), a.Area)
	case domain.ToolHighlight:
		return x.highlight(ctx, a, m)
	case domain.ToolFocusWorkspace:
		output := m.FocusedOutput()
		if a.Workspace == -1 {
			if _, ok := activeWorkspace(m, output); ok {
				return domain.ToolResult{Text: "ok: already shown; " + focusText(m)}, nil
			}
			return domain.ToolResult{}, fmt.Errorf("%w: no active workspace on focused screen", domain.ErrActionFailed)
		}
		// The protocols do not say which windows a workspace holds, so
		// whatever has focus once focus and workspaces have settled is
		// accepted, even a window that took it on its own, without user
		// input. Any later change trips the guard.
		return x.gesture(m, 0, focusedID, x.thenSettle(ctx, func() (model, error) {
			if err := x.client.ActivateWorkspace(ctx, output, a.Workspace); err != nil {
				return model{}, err
			}
			return x.waitModel(ctx, func(m model) (bool, error) {
				w, ok := m.Workspace(output, a.Workspace)
				if !ok {
					return false, domain.ErrStaleTarget
				}
				return w.Active, nil
			})
		}))
	case domain.ToolFocusWindow, domain.ToolToggleFullscreen, domain.ToolCloseWindow:
		w, ok := m.Window(a.Window)
		if !ok {
			return domain.ToolResult{}, domain.ErrStaleTarget
		}
		before := focusedID(m)
		expected := func(after model) uint64 {
			switch {
			case a.Tool == domain.ToolFocusWindow:
				return w.ID
			case a.Tool == domain.ToolCloseWindow && before == w.ID:
				// The compositor picks the next focus.
				return focusedID(after)
			default:
				return before
			}
		}
		return x.gesture(m, a.Window, expected, x.thenSettle(ctx, func() (model, error) {
			switch a.Tool {
			case domain.ToolFocusWindow:
				if err := x.client.Activate(ctx, w.ID); err != nil {
					return model{}, err
				}
				if err := x.guard.waitFocus(ctx, w.ID, actionTimeout); err != nil {
					return model{}, err
				}
				return x.client.Snapshot(), nil
			case domain.ToolToggleFullscreen:
				if err := x.client.SetFullscreen(ctx, w.ID, !w.Fullscreen); err != nil {
					return model{}, err
				}
				return x.waitModel(ctx, func(m model) (bool, error) {
					v, ok := m.Window(w.ID)
					if !ok {
						return false, domain.ErrStaleTarget
					}
					return v.Fullscreen != w.Fullscreen, nil
				})
			default:
				if err := x.client.Close(ctx, w.ID); err != nil {
					return model{}, err
				}
				return x.waitModel(ctx, func(m model) (bool, error) { _, ok := m.Window(w.ID); return !ok, nil })
			}
		}))
	default:
		return domain.ToolResult{}, fmt.Errorf("%w: %s is not a desktop tool", domain.ErrActionFailed, a.Tool)
	}
}

// gesture runs a window or workspace request. On success, expected names the
// focus the gesture may leave from the model where it completed; any other
// focus trips the guard. Failed or uncertain gestures keep the focus from before,
// unless their change arrived and only did not settle (errUnsettled).
func (x *executor) gesture(before model, id uint64, expected func(after model) uint64, run func() (model, error)) (domain.ToolResult, error) {
	if err := x.guard.begin(false); err != nil {
		return domain.ToolResult{}, err
	}
	focus := focusedID(before)
	after, err := run()
	if err == nil || errors.Is(err, errUnsettled) {
		focus = expected(after)
	}
	x.guard.settle(focus)
	if loss := x.guard.LossErr(); loss != nil {
		return domain.ToolResult{}, loss
	}
	if err != nil {
		return domain.ToolResult{}, err
	}
	return domain.ToolResult{Text: deltaText(after, id)}, nil
}

// thenSettle follows a successful request with settled. One actionTimeout
// covers both waits.
func (x *executor) thenSettle(ctx context.Context, run func() (model, error)) func() (model, error) {
	return func() (model, error) {
		limit := time.NewTimer(actionTimeout)
		defer limit.Stop()
		if _, err := run(); err != nil {
			return model{}, err
		}
		return x.settled(ctx, limit.C)
	}
}

// settled waits until a gesture's effects stop arriving and returns the model.
// A compositor reports focus and workspaces through separate protocols in no
// fixed order, so the change a gesture waited for can precede the rest: taken
// for the user's, or leaving the next gesture an outdated model. Other changes,
// such as titles, do not delay it. At limit the action is uncertain, as when
// its change does not arrive. A canceled or unsettled wait returns the latest
// model with errUnsettled.
func (x *executor) settled(ctx context.Context, limit <-chan time.Time) (model, error) {
	quiet := time.NewTimer(settleQuiet)
	defer quiet.Stop()
	changed := x.client.Changed()
	last := shownState(x.client.Snapshot())
	for {
		select {
		case <-changed:
			changed = x.client.Changed()
			if now := shownState(x.client.Snapshot()); now != last {
				last = now
				quiet.Reset(settleQuiet)
			}
			continue
		case <-quiet.C:
			return x.client.Snapshot(), x.guard.check()
		case <-limit:
			if err := x.guard.check(); err != nil {
				return model{}, err
			}
			return x.client.Snapshot(), fmt.Errorf("%w: %w", domain.ErrActionUncertain, errUnsettled)
		case <-x.guard.done:
			if err := x.LossErr(); err != nil {
				return model{}, err
			}
			return model{}, context.Canceled
		case <-ctx.Done():
			return x.client.Snapshot(), fmt.Errorf("%w: %w", errUnsettled, ctx.Err())
		}
	}
}

// shownState names the focus and the workspace shown on each screen.
func shownState(m model) string {
	s := fmt.Sprint(focusOf(m))
	for _, o := range m.Outputs {
		if w, ok := activeWorkspace(m, o.Name); ok {
			s += fmt.Sprintf(" %q#%d", o.Name, w.Number)
		}
	}
	return s
}

func (x *executor) waitModel(ctx context.Context, matched func(model) (bool, error)) (model, error) {
	return x.waitModelFor(ctx, actionTimeout, matched)
}

func (x *executor) waitModelFor(ctx context.Context, timeout time.Duration, matched func(model) (bool, error)) (model, error) {
	timer := time.NewTimer(timeout)
	defer timer.Stop()
	timedOut := false
	for {
		changed := x.client.Changed()
		if err := x.guard.check(); err != nil {
			return model{}, err
		}
		if err := ctx.Err(); err != nil {
			return model{}, err
		}
		m := x.client.Snapshot()
		if ok, err := matched(m); ok || err != nil {
			return m, err
		}
		if timedOut {
			return model{}, fmt.Errorf("%w: compositor did not report the requested change", domain.ErrActionUncertain)
		}
		select {
		case <-changed:
		case <-x.Lost():
			return model{}, x.LossErr()
		case <-x.guard.done:
			if err := x.LossErr(); err != nil {
				return model{}, err
			}
			return model{}, context.Canceled
		case <-ctx.Done():
			return model{}, ctx.Err()
		case <-timer.C:
			timedOut = true
		}
	}
}

func (x *executor) Prompt(a domain.Action) string {
	name := fmt.Sprintf("window %d", a.Window)
	if w, ok := x.client.Snapshot().Window(a.Window); ok && w.AppID != "" {
		name = cleanText(w.AppID, maxAppIDRunes)
	}
	return "Close " + name + "?"
}

func deltaText(m model, id uint64) string {
	if id == 0 {
		return "ok: " + focusText(m)
	}
	if w, ok := m.Window(id); ok {
		return fmt.Sprintf("ok: %s; %s", windowSummary(w), focusText(m))
	}
	return fmt.Sprintf("ok: window %d closed; %s", id, focusText(m))
}

func focusText(m model) string {
	output := m.FocusedOutput()
	text := cleanText(output, 32)
	if w, ok := activeWorkspace(m, output); ok {
		text += fmt.Sprintf(" shows #%d", w.Number)
	}
	if id := focusedID(m); id != 0 {
		return fmt.Sprintf("%s, focused %d", text, id)
	}
	if text == "" {
		return "no focused window"
	}
	return text + ", no focused window"
}

func (x *executor) look(ctx context.Context, output string) (domain.ToolResult, error) {
	if x.looker == nil {
		return domain.ToolResult{}, fmt.Errorf("%w: screen look is unavailable", domain.ErrActionFailed)
	}
	if x.highlighter != nil {
		if err := x.highlighter.Clear(); err != nil {
			x.log.Warn().Err(err).Msg("clear highlight before look")
		}
	}
	return x.looker.look(ctx, output)
}

func (x *executor) highlight(ctx context.Context, a domain.Action, m model) (domain.ToolResult, error) {
	if x.looker == nil || x.highlighter == nil {
		return domain.ToolResult{}, fmt.Errorf("%w: highlight is unavailable", domain.ErrActionFailed)
	}
	look, ok := x.looker.last()
	// Like hand actions, the last look must show the screen that has focus.
	if !ok || a.Area == nil || look.output != m.FocusedOutput() {
		return domain.ToolResult{}, fmt.Errorf("%w: call look before highlighting an area", domain.ErrActionFailed)
	}
	out, ok := modelOutput(m, look.output)
	if !ok || out.LogicalW != look.logicalW || out.LogicalH != look.logicalH {
		return domain.ToolResult{}, domain.ErrStaleTarget
	}
	area := *a.Area
	r, ok := x.looker.toLogical(area.X, area.Y, area.W, area.H)
	if !ok {
		return domain.ToolResult{}, fmt.Errorf("%w: area is outside the screen", domain.ErrActionFailed)
	}
	if err := x.highlighter.Show(ctx, domain.Highlight{Output: look.output, OutputW: look.logicalW, OutputH: look.logicalH, Rect: r, Label: a.Label}); err != nil {
		if ctx.Err() != nil {
			return domain.ToolResult{}, ctx.Err()
		}
		return domain.ToolResult{}, fmt.Errorf("%w: highlight: %w", domain.ErrActionFailed, err)
	}
	return domain.ToolResult{Text: "ok: highlighted area on " + cleanText(look.output, 32)}, nil
}

func (x *executor) handAction(ctx context.Context, a domain.Action) (domain.ToolResult, error) {
	if x.hands == nil || x.looker == nil {
		return domain.ToolResult{}, fmt.Errorf("%w: call look first", domain.ErrActionFailed)
	}
	look, ok := x.looker.last()
	if !ok {
		return domain.ToolResult{}, fmt.Errorf("%w: call look first", domain.ErrActionFailed)
	}
	pointer := a.Tool == domain.ToolClick || a.Tool == domain.ToolScroll
	if pointer && (a.X < 0 || a.Y < 0 || a.X >= look.imageW || a.Y >= look.imageH) {
		return domain.ToolResult{}, fmt.Errorf("%w: point is outside the image", domain.ErrActionFailed)
	}
	switch a.Tool {
	case domain.ToolClick:
		if a.Button != "left" && a.Button != "right" && a.Button != "middle" || a.Count < 1 || a.Count > 2 {
			return domain.ToolResult{}, domain.ErrBadToolCall
		}
	case domain.ToolScroll:
		if a.DY == 0 || a.DY < -20 || a.DY > 20 {
			return domain.ToolResult{}, domain.ErrBadToolCall
		}
	}
	validate := func() error { return x.checkHand(look.output, !pointer) }
	if err := validate(); err != nil {
		return domain.ToolResult{}, err
	}
	if err := x.guard.beginGesture(true, !pointer); err != nil {
		return domain.ToolResult{}, err
	}
	var err error
	if pointer {
		err = x.hands.pointer(ctx, look, a, validate)
	} else {
		err = x.hands.keyAction(ctx, a, validate)
	}
	x.guard.settleHand()
	if loss := x.guard.LossErr(); loss != nil {
		return domain.ToolResult{}, loss
	}
	if err != nil {
		if errors.Is(err, domain.ErrStaleTarget) || errors.Is(err, domain.ErrActionFailed) || ctx.Err() != nil {
			return domain.ToolResult{}, err
		}
		return domain.ToolResult{}, fmt.Errorf("%w: %w", domain.ErrActionFailed, err)
	}
	if !pointer {
		text := "typed text"
		if a.Tool == domain.ToolPressKey {
			text = "pressed " + a.Keys
		}
		return domain.ToolResult{Text: "ok: " + text + "; " + focusText(x.client.Snapshot())}, nil
	}
	verb := "clicked"
	if a.Tool == domain.ToolScroll {
		verb = "scrolled"
	}
	return domain.ToolResult{Text: fmt.Sprintf("ok: %s at %d,%d; %s", verb, a.X, a.Y, focusText(x.client.Snapshot()))}, nil
}
