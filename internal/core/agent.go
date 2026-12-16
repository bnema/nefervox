package core

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"bnema.dev/nefervox/internal/domain"
	"bnema.dev/nefervox/internal/ports"
)

// Agent executes final transcripts in isolated headless workspaces.
type Agent struct {
	Planner    ports.Planner
	Workspaces ports.Workspaces
	Limits     domain.AgentLimits
	Log        *slog.Logger
}

var _ ports.CommandSink = (*Agent)(nil)

func (a *Agent) Submit(ctx context.Context, mode domain.CommandMode, text string) (_ domain.CommandResult, err error) {
	start := time.Now()
	var turns, actions, shots int
	var openTime, firstAction time.Duration
	defer func() {
		log := a.Log
		if log == nil {
			log = slog.Default()
		}
		// Provider and adapter errors may contain task text. Log only the type.
		var errType string
		if err != nil {
			errType = fmt.Sprintf("%T", err)
		}
		log.Info("headless command", "turns", turns, "actions", actions, "shots", shots,
			"open_ms", openTime.Milliseconds(), "first_action_ms", firstAction.Milliseconds(),
			"total_ms", time.Since(start).Milliseconds(), "err", errType)
	}()

	if mode != domain.ModeHeadless {
		return domain.CommandResult{}, domain.ErrCommandUnavailable
	}
	if text == "" {
		return domain.CommandResult{}, domain.ErrNoSpeech
	}
	vision, err := a.Planner.Check()
	if err != nil {
		return domain.CommandResult{}, err
	}
	if err := a.Workspaces.Check(); err != nil {
		return domain.CommandResult{}, err
	}

	limits, defaults := a.Limits, domain.DefaultAgentLimits
	limits.MaxTurns = limitOrDefault(limits.MaxTurns, defaults.MaxTurns)
	limits.MaxActions = limitOrDefault(limits.MaxActions, defaults.MaxActions)
	limits.MaxShots = limitOrDefault(limits.MaxShots, defaults.MaxShots)
	limits.MaxToolErrors = limitOrDefault(limits.MaxToolErrors, defaults.MaxToolErrors)
	limits.ModelRetries = limitOrDefault(limits.ModelRetries, defaults.ModelRetries)
	limits.RetryDelay = limitOrDefault(limits.RetryDelay, defaults.RetryDelay)
	limits.Timeout = limitOrDefault(limits.Timeout, defaults.Timeout)

	timeoutCtx, cancel := context.WithTimeout(ctx, limits.Timeout)
	ctx, cancelOpen := context.WithCancelCause(timeoutCtx)
	type openResult struct {
		ws      ports.Workspace
		err     error
		elapsed time.Duration
	}
	opened := make(chan openResult, 1)
	go func() {
		before := time.Now()
		ws, err := a.Workspaces.Open(ctx, vision)
		if err != nil {
			cancelOpen(err)
		}
		opened <- openResult{ws, err, time.Since(before)}
	}()
	var ws ports.Workspace
	var openErr error
	receive := func(r openResult) {
		ws, openErr, openTime = r.ws, r.err, r.elapsed
		opened = nil
	}
	defer func() {
		cancel()
		cancelOpen(nil)
		if opened != nil {
			receive(<-opened)
		}
		if ws != nil {
			if closeErr := ws.Close(); closeErr != nil {
				err = errors.Join(err, closeErr)
			}
		}
	}()
	runError := func() error {
		if err := agentContextError(timeoutCtx); err != nil {
			return err
		}
		return context.Cause(ctx)
	}
	waitWorkspace := func() error {
		if opened != nil {
			select {
			case r := <-opened:
				receive(r)
			case <-ctx.Done():
			}
		}
		if err := runError(); err != nil {
			return err
		}
		return openErr
	}

	conv := a.Planner.Begin(text, vision)
	var finished bool
	var summary string
	retries, toolErrors := 0, 0
	for turn := 0; turn < limits.MaxTurns && !finished; {
		if turns > 0 {
			if err := runError(); err != nil {
				return domain.CommandResult{}, err
			}
		}
		turnCtx, cancelTurn := context.WithCancel(ctx)
		var abortErr error
		act := func(call domain.ToolCall) domain.ToolResult {
			res := domain.ToolResult{CallID: call.ID}
			fail := func(message string) domain.ToolResult {
				res.Text, res.Image, res.IsError = message, nil, true
				return res
			}
			abort := func(err error) domain.ToolResult {
				abortErr = err
				cancelTurn()
				return fail(err.Error())
			}
			toolError := func(err error) domain.ToolResult {
				toolErrors++
				if toolErrors >= limits.MaxToolErrors {
					abort(domain.ErrAgentLimit)
				}
				return fail(err.Error())
			}
			if abortErr != nil || finished {
				return fail("not executed")
			}
			if err := runError(); err != nil {
				return abort(err)
			}
			action, err := domain.ParseAction(call)
			if err != nil || action.Tool == domain.ToolLook && !vision {
				return toolError(domain.ErrBadToolCall)
			}
			if action.Tool == domain.ToolFinish {
				summary, finished = action.Summary, true
				res.Text = "ok"
				return res
			}
			if err := waitWorkspace(); err != nil {
				return abort(err)
			}
			if actions >= limits.MaxActions || action.Tool == domain.ToolLook && shots >= limits.MaxShots {
				return abort(domain.ErrAgentLimit)
			}
			if actions == 0 {
				firstAction = time.Since(start)
			}
			actions++
			if action.Tool == domain.ToolLook {
				shots++
			}
			res, err = executeAgentAction(turnCtx, ws, action, res)
			if errors.Is(err, domain.ErrSessionLost) {
				return abort(err)
			}
			if ctxErr := runError(); ctxErr != nil {
				return abort(ctxErr)
			}
			if errors.Is(err, domain.ErrActionFailed) || errors.Is(err, domain.ErrActionUncertain) {
				return toolError(err)
			}
			if err != nil {
				return abort(err)
			}
			toolErrors = 0
			return res
		}
		turns++
		calls, err := conv.Turn(turnCtx, act)
		cancelTurn()
		if abortErr != nil {
			return domain.CommandResult{}, abortErr
		}
		if ctxErr := runError(); ctxErr != nil {
			return domain.CommandResult{}, ctxErr
		}
		if err != nil {
			if calls != 0 || !errors.Is(err, domain.ErrModelTransient) || retries >= limits.ModelRetries {
				return domain.CommandResult{}, err
			}
			retries++
			timer := time.NewTimer(limits.RetryDelay)
			select {
			case <-timer.C:
			case <-ctx.Done():
			}
			timer.Stop()
			if err := runError(); err != nil {
				return domain.CommandResult{}, err
			}
			continue
		}
		if !finished && calls == 0 {
			return domain.CommandResult{}, domain.ErrAgentStopped
		}
		turn++
	}
	if !finished {
		return domain.CommandResult{}, domain.ErrAgentLimit
	}
	if err := waitWorkspace(); err != nil {
		return domain.CommandResult{}, err
	}
	artifact, err := ws.Keep(ctx)
	if err != nil {
		if ctxErr := runError(); ctxErr != nil {
			return domain.CommandResult{}, ctxErr
		}
		return domain.CommandResult{}, err
	}
	return domain.CommandResult{Summary: summary, Artifact: artifact}, nil
}

func executeAgentAction(ctx context.Context, ws ports.Workspace, action domain.Action, res domain.ToolResult) (domain.ToolResult, error) {
	var obs domain.Observation
	var err error
	switch action.Tool {
	case domain.ToolReadDocument:
		res.Text, err = ws.Document(ctx)
		return res, err
	case domain.ToolLook:
		res.Image, err = ws.Look(ctx)
		res.Text = "screenshot attached"
		return res, err
	case domain.ToolTypeText:
		obs, err = ws.Type(ctx, action.Text)
	case domain.ToolPressKey:
		obs, err = ws.Key(ctx, action.Key)
	}
	if err != nil {
		return res, err
	}
	if !obs.EditorFocused {
		return res, domain.ErrUnexpectedState
	}
	res.Text = fmt.Sprintf("ok: editor focused, %d window(s)", obs.Windows)
	return res, nil
}

func agentContextError(ctx context.Context) error {
	switch ctx.Err() {
	case context.Canceled:
		return domain.ErrCanceled
	case context.DeadlineExceeded:
		return fmt.Errorf("%w: %w", domain.ErrAgentLimit, context.DeadlineExceeded)
	default:
		return nil
	}
}

func limitOrDefault[T int | time.Duration](value, fallback T) T {
	if value == 0 {
		return fallback
	}
	return value
}
