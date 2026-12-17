package desktop

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"time"

	"bnema.dev/libnefer/control"

	"bnema.dev/nefervox/internal/domain"
)

const (
	// actionTimeout bounds the server-side wait of one control request.
	actionTimeout = 5 * time.Second
	// revTimeout bounds the wait for the state a reply reported.
	revTimeout = 2 * time.Second
	// focusMark is the temporary mark focus_window moves the focus with.
	focusMark = "nvx-focus"
	// cleanupTimeout bounds the removal of focusMark after a failure.
	cleanupTimeout = time.Second
)

// Run executes one desktop tool. Window gestures go through targeted control
// actions; highlight and look only read the desktop.
func (x *executor) Run(ctx context.Context, a domain.Action) (domain.ToolResult, error) {
	switch a.Tool {
	case domain.ToolMoveWindow:
		return x.moveWindow(ctx, a)
	case domain.ToolFocusWindow:
		return x.gesture(ctx, a.Window, func(ctx context.Context) (control.Reply, error) {
			// A failed or timed-out mark may still have been applied.
			if rep, err := x.do(ctx, "mark "+focusMark, control.TargetWindow(a.Window)); err != nil {
				x.dropFocusMark(ctx)
				return rep, err
			}
			rep, err := x.do(ctx, "focus-mark "+focusMark+"; unmark "+focusMark)
			if err != nil {
				x.dropFocusMark(ctx)
			}
			return rep, err
		})
	case domain.ToolToggleFullscreen:
		return x.targeted(ctx, a.Window, "toggle-fullscreen")
	case domain.ToolToggleFloating:
		return x.targeted(ctx, a.Window, "toggle-floating")
	case domain.ToolCloseWindow:
		return x.targeted(ctx, a.Window, "close-window")
	case domain.ToolFocusWorkspace:
		return x.focusWorkspace(ctx, a)
	case domain.ToolHighlight:
		return x.highlight(ctx, a)
	case domain.ToolLook:
		return x.look(ctx, a)
	}
	return domain.ToolResult{}, fmt.Errorf("%w: %s is not a desktop tool", domain.ErrActionFailed, a.Tool)
}

// Prompt names the window a confirmed action applies to.
func (x *executor) Prompt(a domain.Action) string {
	st, _ := x.guard.current()
	name := "window " + strconv.FormatUint(a.Window, 10)
	if w, ok := findWindow(st, a.Window); ok && w.AppID != "" {
		name = cleanText(w.AppID, maxAppIDRunes)
	}
	return "Close " + name + "?"
}

func (x *executor) targeted(ctx context.Context, id uint64, action string) (domain.ToolResult, error) {
	return x.gesture(ctx, id, func(ctx context.Context) (control.Reply, error) {
		return x.do(ctx, action, control.TargetWindow(id))
	})
}

func (x *executor) moveWindow(ctx context.Context, a domain.Action) (domain.ToolResult, error) {
	n := a.Workspace
	if n < 0 { // "current"
		st, _ := x.guard.current()
		output, current, ok := currentWorkspace(st)
		if !ok {
			return domain.ToolResult{}, fmt.Errorf("%w: the focused screen shows no numbered workspace", domain.ErrActionFailed)
		}
		if w, found := findWindow(st, a.Window); found && w.Output != output {
			return domain.ToolResult{}, fmt.Errorf("%w: window is on another screen", domain.ErrActionFailed)
		}
		n = current
	}
	return x.targeted(ctx, a.Window, "move-window-to-workspace "+strconv.Itoa(n))
}

func (x *executor) focusWorkspace(ctx context.Context, a domain.Action) (domain.ToolResult, error) {
	if a.Workspace < 0 {
		if err := x.guard.check(); err != nil {
			return domain.ToolResult{}, err
		}
		st, _ := x.guard.current()
		return domain.ToolResult{Text: "ok: already shown; " + focusText(st)}, nil
	}
	return x.gesture(ctx, 0, func(ctx context.Context) (control.Reply, error) {
		return x.do(ctx, "focus-workspace "+strconv.Itoa(a.Workspace))
	})
}

// gesture runs one desktop change: it checks the guard and that window id
// (0: none) still exists, arms the guard, runs send, then waits for the
// reply's state and records its focus. Every path that armed the guard
// settles it.
func (x *executor) gesture(ctx context.Context, id uint64, send func(context.Context) (control.Reply, error)) (domain.ToolResult, error) {
	if err := x.guard.begin(); err != nil {
		return domain.ToolResult{}, err
	}
	var rep control.Reply
	settled := false
	settle := func() {
		if !settled {
			settled = true
			x.guard.settle(rep.Rev, rep.State.FocusedID())
		}
	}
	defer settle()
	if id != 0 {
		st, _ := x.guard.current()
		if _, ok := findWindow(st, id); !ok {
			return domain.ToolResult{}, domain.ErrStaleTarget
		}
	}
	rep, err := send(ctx)
	if err != nil {
		return domain.ToolResult{}, mapError(ctx, err)
	}
	if rep.Rev != 0 {
		wait, cancel := context.WithTimeout(ctx, revTimeout)
		werr := x.guard.waitRev(wait, rep.Rev)
		cancel()
		switch {
		case ctx.Err() != nil:
			return domain.ToolResult{}, ctx.Err()
		case errors.Is(werr, context.DeadlineExceeded):
			// The stream lags; the guard still checks the later states.
			x.log.Warn().Uint64("rev", rep.Rev).Msg("desktop state stream lags")
		case werr != nil:
			return domain.ToolResult{}, werr
		}
	}
	settle()
	if err := x.guard.check(); err != nil {
		return domain.ToolResult{}, err
	}
	return domain.ToolResult{Text: deltaText(rep.State, id)}, nil
}

// dropFocusMark removes the focus mark after a failed mark or focus request, so no
// stray mark stays on the window. It is best effort and runs even when ctx
// is already canceled.
func (x *executor) dropFocusMark(ctx context.Context) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), cleanupTimeout)
	defer cancel()
	if _, err := x.client.Do(ctx, "unmark "+focusMark, control.Timeout(cleanupTimeout)); err != nil {
		x.log.Debug().Str("err", domain.ErrorClass(err)).Msg("desktop focus mark cleanup")
	}
}

func (x *executor) do(ctx context.Context, action string, opts ...control.ReqOption) (control.Reply, error) {
	opts = append(opts, control.Wait(control.Settled), control.Timeout(actionTimeout))
	return x.client.Do(ctx, action, opts...)
}

// mapError turns a control error into a tool error (ErrActionFailed,
// ErrActionUncertain) or an abort error.
func mapError(ctx context.Context, err error) error {
	var cerr *control.Error
	switch {
	case ctx.Err() != nil:
		return ctx.Err()
	case errors.Is(err, control.ErrLocked):
		return domain.ErrDesktopLocked
	case errors.Is(err, control.ErrNoTarget):
		return domain.ErrStaleTarget
	case errors.Is(err, control.ErrTimeout):
		return fmt.Errorf("%w: %w", domain.ErrActionUncertain, err)
	case errors.As(err, &cerr), errors.Is(err, control.ErrNotAllowed), errors.Is(err, control.ErrInvalidArgument):
		return fmt.Errorf("%w: %w", domain.ErrActionFailed, err)
	default: // transport, closed client, protocol
		return fmt.Errorf("%w: %w", domain.ErrSessionLost, err)
	}
}

// deltaText summarizes the state after a gesture on window id (0: none).
func deltaText(st control.State, id uint64) string {
	text := "ok: "
	if id != 0 {
		if w, ok := findWindow(st, id); ok {
			text += "window " + strconv.FormatUint(id, 10) + " on " + cleanText(w.Output, 32)
			if w.Workspace > 0 {
				text += " #" + strconv.Itoa(w.Workspace)
			}
			if w.Visible {
				text += ", on screen"
			} else {
				text += ", not on screen"
			}
			if w.Fullscreen {
				text += ", fullscreen"
			}
			if w.Floating && !w.Hidden {
				text += ", floating"
			}
			text += "; "
		} else {
			text += "window " + strconv.FormatUint(id, 10) + " closed; "
		}
	}
	return text + focusText(st)
}

func focusText(st control.State) string {
	text := ""
	if output, n, ok := currentWorkspace(st); ok {
		text = cleanText(output, 32) + " shows #" + strconv.Itoa(n) + ", "
	}
	if f := st.FocusedID(); f != 0 {
		return text + "focused " + strconv.FormatUint(f, 10)
	}
	return text + "no window focused"
}

// highlight shows a ring around the window or an area of its last image.
// It reads the desktop only: it does not arm the guard.
func (x *executor) highlight(ctx context.Context, a domain.Action) (domain.ToolResult, error) {
	if err := x.guard.check(); err != nil {
		return domain.ToolResult{}, err
	}
	if x.highlighter == nil {
		return domain.ToolResult{}, fmt.Errorf("%w: highlight is not available", domain.ErrActionFailed)
	}
	if x.displayErr != nil {
		return domain.ToolResult{}, x.displayErr
	}
	st, _ := x.guard.current()
	if _, ok := findWindow(st, a.Window); !ok {
		return domain.ToolResult{}, domain.ErrStaleTarget
	}
	output, rect, visible := windowRect(st, a.Window)
	if !visible {
		return domain.ToolResult{}, fmt.Errorf("%w: window not on screen; focus it first", domain.ErrActionFailed)
	}
	winRect, scale := rect, outputScale(st, output)
	if a.Area != nil {
		if x.looker == nil {
			return domain.ToolResult{}, fmt.Errorf("%w: an area needs look, which is not available", domain.ErrActionFailed)
		}
		var err error
		if rect, err = x.looker.area(a.Window, *a.Area, rect, scale); err != nil {
			return domain.ToolResult{}, err
		}
	}
	x.logHighlight(a, output, scale, winRect, rect)
	region, err := onOutput(st, domain.Highlight{Output: output, Rect: rect, Label: a.Label})
	if err != nil {
		return domain.ToolResult{}, err
	}
	if err := x.highlighter.Show(ctx, region); err != nil {
		if ctx.Err() != nil {
			return domain.ToolResult{}, ctx.Err()
		}
		return domain.ToolResult{}, fmt.Errorf("%w: highlight: %w", domain.ErrActionFailed, err)
	}
	return domain.ToolResult{Text: "ok: highlighted window " + strconv.FormatUint(a.Window, 10) + " on " + cleanText(output, 32)}, nil
}

// logHighlight logs the mapping of a highlight at debug level.
func (x *executor) logHighlight(a domain.Action, output string, scale float64, winRect, rect domain.Rect) {
	ev := x.log.Debug()
	if ev == nil {
		return
	}
	ev = ev.Uint64("window", a.Window).Str("output", output).Float64("scale", scale).
		Str("window_rect", rectText(winRect)).Str("rect", rectText(rect))
	if a.Area != nil {
		s := x.looker.sizes[a.Window]
		ev = ev.Str("area", rectText(*a.Area)).Str("frame", sizeText(s.frameW, s.frameH)).
			Str("image", sizeText(s.imageW, s.imageH))
	}
	ev.Msg("desktop highlight")
}

// onOutput sets h's output size from st, when known, and refuses a
// rectangle that does not intersect that output.
func onOutput(st control.State, h domain.Highlight) (domain.Highlight, error) {
	o, ok := findOutput(st, h.Output)
	if !ok {
		return h, nil
	}
	h.OutputW, h.OutputH = o.Width, o.Height
	r := h.Rect
	if o.Width > 0 && o.Height > 0 && (r.X >= o.Width || r.Y >= o.Height || r.X+r.W <= 0 || r.Y+r.H <= 0) {
		return h, fmt.Errorf("%w: the area is off the window's output; check it against the last look", domain.ErrActionFailed)
	}
	return h, nil
}

// look captures the window alone. It reads the desktop only.
func (x *executor) look(ctx context.Context, a domain.Action) (domain.ToolResult, error) {
	if err := x.guard.check(); err != nil {
		return domain.ToolResult{}, err
	}
	if x.looker == nil {
		return domain.ToolResult{}, fmt.Errorf("%w: look is not available", domain.ErrActionFailed)
	}
	if x.displayErr != nil {
		return domain.ToolResult{}, x.displayErr
	}
	st, _ := x.guard.current()
	if _, ok := findWindow(st, a.Window); !ok {
		return domain.ToolResult{}, domain.ErrStaleTarget
	}
	res, err := x.looker.look(ctx, a.Window)
	if err != nil {
		return res, err
	}
	if ev := x.log.Debug(); ev != nil {
		s := x.looker.sizes[a.Window]
		output, rect, _ := windowRect(st, a.Window)
		ev.Uint64("window", a.Window).Str("output", output).Float64("scale", outputScale(st, output)).
			Str("window_rect", rectText(rect)).Str("frame", sizeText(s.frameW, s.frameH)).
			Str("image", sizeText(s.imageW, s.imageH)).Int("image_bytes", len(res.Image)).
			Msg("desktop look")
	}
	return res, nil
}

// rectText formats r as "X,Y WxH" for debug logs.
func rectText(r domain.Rect) string {
	return fmt.Sprintf("%d,%d %dx%d", r.X, r.Y, r.W, r.H)
}

func sizeText(w, h int) string { return fmt.Sprintf("%dx%d", w, h) }
