package core

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	"bnema.dev/zerowrap"

	"bnema.dev/nefervox/internal/domain"
	"bnema.dev/nefervox/internal/ports"
)

// Agent executes final transcripts through the selected mode.
type Agent struct {
	Planner          ports.Planner
	Modes            map[domain.CommandMode]ports.Executors
	Confirm          ports.Confirmer
	Timeouts         map[domain.CommandMode]time.Duration // Overrides the tool set by mode.
	Log              zerowrap.Logger                      // the zero Logger discards
	Sessions         ports.SessionStore                   // nil disables recording.
	SessionGap       time.Duration
	SessionRetention time.Duration
	// Provider and Model name the chat model in debug logs only.
	Provider, Model string
}

var _ ports.CommandSink = (*Agent)(nil)

func (a *Agent) Submit(ctx context.Context, mode domain.CommandMode, text string) (result domain.CommandResult, err error) {
	start := time.Now()
	log := a.Log.WithField("component", "agent")
	var turns, actions, shots int
	var openTime, firstAction time.Duration
	defer func() {
		// Provider and adapter errors may contain task text. Log the type and
		// known class, and reserve error text for debug level.
		ev := log.Info().Str("mode", mode.String()).Int("turns", turns).Int("actions", actions).Int("shots", shots).
			Int64("open_ms", openTime.Milliseconds()).Int64("first_action_ms", firstAction.Milliseconds()).
			Int64("total_ms", time.Since(start).Milliseconds()).Str("err", domain.ErrorClass(err))
		if class := domain.KnownErrorClass(err); class != "" {
			ev = ev.Str("err_class", class)
		}
		if err != nil && log.Debug().Enabled() {
			log.Debug().Str("mode", mode.String()).Str("err_text", err.Error()).Msg("agent command error")
		}
		ev.Msg("agent command")
	}()
	log.Debug().Str("mode", mode.String()).Str("provider", a.Provider).Str("model", a.Model).
		Str("text", text).Msg("agent command start")

	recording, prior := a.startRecording(start, mode, text)
	if recording != nil {
		defer func() { recording.finish(result, err) }()
	}

	ex := a.Modes[mode]
	if ex == nil {
		return domain.CommandResult{}, domain.ErrCommandUnavailable
	}
	if text == "" {
		return domain.CommandResult{}, domain.ErrNoSpeech
	}
	vision, err := a.Planner.Check()
	if err != nil {
		return domain.CommandResult{}, err
	}
	if err := ex.Check(); err != nil {
		return domain.CommandResult{}, err
	}

	tools := ex.Tools()
	limits := tools.Limits
	limits.Timeout = limitOrDefault(a.Timeouts[mode], limitOrDefault(limits.Timeout, domain.DefaultAgentLimits.Timeout))
	timeoutCtx, cancel := context.WithTimeout(ctx, limits.Timeout)
	defer cancel()
	ctx, cancelRun := context.WithCancelCause(timeoutCtx)
	defer cancelRun(nil)

	before := time.Now()
	ws, err := ex.Open(ctx, vision)
	openTime = time.Since(before)
	if ws != nil {
		defer func() {
			if closeErr := ws.Close(); closeErr != nil {
				err = errors.Join(err, closeErr)
			}
		}()
	}
	if ctxErr := agentContextError(timeoutCtx); ctxErr != nil {
		return domain.CommandResult{}, ctxErr
	}
	if err != nil {
		return domain.CommandResult{}, err
	}

	lost := ws.Lost()
	var lossOnce sync.Once
	stopForLoss := func() {
		lossOnce.Do(func() {
			cause := ws.LossErr()
			if cause == nil {
				cause = domain.ErrSessionLost
			}
			cancelRun(cause)
		})
	}
	if lost != nil {
		done := make(chan struct{})
		go func() {
			defer close(done)
			select {
			case <-lost:
				stopForLoss()
			case <-ctx.Done():
			}
		}()
		defer func() {
			cancelRun(nil)
			<-done
		}()
	}
	runError := func() error {
		if err := agentContextError(timeoutCtx); err != nil {
			return err
		}
		// Check the signal directly as well: the watcher may not have run yet.
		select {
		case <-lost:
			stopForLoss()
		default:
		}
		return context.Cause(ctx)
	}
	if err := runError(); err != nil {
		return domain.CommandResult{}, err
	}
	vision = vision && ws.Vision()
	// Only advertised tools run: a model may name a tool it was not offered.
	advertised := make(map[domain.ToolName]bool)
	for _, spec := range tools.Specs(vision) {
		advertised[spec.Name] = true
	}
	conv := a.Planner.Begin(domain.PlanRequest{
		Text: text, Brief: ws.Brief(), Vision: vision, Tools: tools,
		History: domain.RenderSessionContext(prior, 6000),
	})
	sessionAccess := sessionToolAccess{listed: make(map[string]bool), read: make(map[string]bool)}
	var finished bool
	declinedTurn := -1 // the turn in which the user declined, -1 if none
	var summary, title string
	retries, toolErrors := 0, 0
	for turn := 0; turn < limits.MaxTurns && !finished; {
		if err := runError(); err != nil {
			return domain.CommandResult{}, err
		}
		turnCtx, cancelTurn := context.WithCancel(ctx)
		var abortErr error
		run := func(call domain.ToolCall) domain.ToolResult {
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
			if !advertised[domain.ToolName(call.Name)] {
				return toolError(domain.ErrBadToolCall)
			}
			action, err := tools.Parse(call)
			if err != nil {
				return toolError(domain.ErrBadToolCall)
			}
			if action.Tool == domain.ToolRecentSessions || action.Tool == domain.ToolReadSession {
				if mode != domain.ModeDesktop {
					return toolError(domain.ErrBadToolCall)
				}
				text, err := a.sessionTool(action, &sessionAccess)
				if err != nil {
					return toolError(err)
				}
				toolErrors = 0
				res.Text = text
				return res
			}
			if action.Tool == domain.ToolLaunch {
				catalog, ok := ws.(ports.LaunchExecutor)
				if !ok || !catalog.HasApp(action.App) {
					return toolError(domain.ErrBadToolCall)
				}
			}
			if action.Tool == domain.ToolFinish {
				summary, title, finished = action.Summary, action.Title, true
				res.Text = "ok"
				return res
			}
			takesShot := action.Tool == domain.ToolLook || action.Tool == domain.ToolZoom
			if actions >= limits.MaxActions || takesShot && shots >= limits.MaxShots {
				return abort(domain.ErrAgentLimit)
			}
			ask := func(req domain.ConfirmRequest) (bool, error) {
				// The answer is user input, not a takeover.
				ws.Pause()
				defer ws.Resume()
				return a.Confirm.Confirm(turnCtx, req)
			}
			confirm := func(prompt func() string) (domain.ToolResult, bool) {
				// One refusal stands for the whole command: never ask again.
				// Calls batched in the declining turn were planned before the
				// model saw the refusal, so they are rejected without counting.
				// Asking again in a later turn is a tool error, so a model that
				// keeps retrying stops at MaxToolErrors.
				if declinedTurn == turn {
					return fail(errDeclinedEarlier.Error()), false
				}
				if declinedTurn >= 0 {
					return toolError(errDeclinedEarlier), false
				}
				if a.Confirm == nil {
					return fail(domain.ErrDeclined.Error()), false
				}
				ok, err := ask(domain.ConfirmRequest{Prompt: prompt()})
				if ctxErr := runError(); ctxErr != nil {
					return abort(ctxErr), false
				}
				if err != nil {
					return abort(err), false
				}
				if !ok {
					declinedTurn = turn
					return fail(domain.ErrDeclined.Error()), false
				}
				return domain.ToolResult{}, true
			}
			count := func() {
				if actions == 0 {
					firstAction = time.Since(start)
				}
				actions++
			}
			if action.Tool == domain.ToolAskUser {
				count()
				res.Text = "user answered no"
				if a.Confirm != nil {
					yes, err := ask(domain.ConfirmRequest{Prompt: domain.SanitizeLine(action.Question, 300), Question: true})
					if ctxErr := runError(); ctxErr != nil {
						return abort(ctxErr)
					}
					switch {
					case errors.Is(err, domain.ErrQuestionTimedOut):
						res.Text = "no answer (timed out): treat as no"
					case err != nil:
						return abort(err)
					case yes:
						res.Text = "user answered yes"
					}
				}
				toolErrors = 0
				return res
			}
			execute := func(action domain.Action, countAction bool) domain.ToolResult {
				if err := runError(); err != nil {
					return abort(err)
				}
				if tools.Confirm(action) {
					if result, ok := confirm(func() string { return ws.Prompt(action) }); !ok {
						return result
					}
				}
				if prompt, need := ws.Authorize(action); need {
					if result, ok := confirm(func() string { return prompt }); !ok {
						return result
					}
					ws.Granted(action)
				}
				if countAction {
					count()
				}
				if takesShot {
					shots++
				}
				result, err := ws.Run(turnCtx, action)
				if ctxErr := runError(); ctxErr != nil {
					return abort(ctxErr)
				}
				if errors.Is(err, domain.ErrActionFailed) || errors.Is(err, domain.ErrActionUncertain) || errors.Is(err, domain.ErrKeyboardTargetUnverified) {
					return toolError(err)
				}
				if err != nil {
					return abort(err)
				}
				return result
			}
			if action.Tool == domain.ToolSteps {
				count()
				lines := make([]string, 0, len(action.Steps))
				for i, step := range action.Steps {
					if res.IsError {
						lines = append(lines, fmt.Sprintf("%d not run", i+1))
						continue
					}
					result := execute(step, false)
					res.IsError = result.IsError
					if res.IsError {
						lines = append(lines, fmt.Sprintf("%d failed: %s", i+1, result.Text))
					} else {
						lines = append(lines, fmt.Sprintf("%d ok: %s", i+1, strings.TrimPrefix(result.Text, "ok: ")))
					}
				}
				res.Text = strings.Join(lines, "\n")
			} else {
				res = execute(action, true)
				res.CallID = call.ID
			}
			if !res.IsError {
				toolErrors = 0
			}
			return res
		}
		act := func(call domain.ToolCall) domain.ToolResult {
			res := run(call)
			logToolCall(log, call, res)
			if recording != nil {
				recording.append(domain.SessionEvent{
					Type: domain.SessionEventTool, Tool: call.Name,
					Args: domain.SanitizeLine(string(call.Args), 500), Result: domain.SanitizeLine(res.Text, 500), IsError: res.IsError,
				})
			}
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
	if err := runError(); err != nil {
		return domain.CommandResult{}, err
	}
	artifact, err := ws.Keep(ctx)
	if ctxErr := runError(); ctxErr != nil {
		return domain.CommandResult{}, errors.Join(ctxErr, err)
	}
	if err != nil {
		return domain.CommandResult{}, err
	}
	log.Debug().Str("summary", summary).Str("artifact", artifact).Msg("agent summary")
	return domain.CommandResult{Summary: summary, Artifact: artifact, Title: title, Report: mode == domain.ModeDesktop}, nil
}

// debugResultRunes caps the tool result text in debug logs.
const debugResultRunes = 500

// logToolCall logs one tool call and its result at debug level. Images are
// logged by size only.
func logToolCall(log zerowrap.Logger, call domain.ToolCall, res domain.ToolResult) {
	ev := log.Debug()
	if ev == nil {
		return
	}
	ev = ev.Str("tool", call.Name).Str("call_id", call.ID)
	if json.Valid(call.Args) {
		ev = ev.RawJSON("args", call.Args)
	} else {
		ev = ev.Str("args", string(call.Args))
	}
	ev = ev.Str("result", truncateRunes(res.Text, debugResultRunes)).Bool("is_error", res.IsError)
	if len(res.Image) != 0 {
		ev = ev.Int("image_bytes", len(res.Image))
	}
	ev.Msg("agent tool call")
}

// truncateRunes cuts s to at most n runes, marking a cut with "…".
func truncateRunes(s string, n int) string {
	i := 0
	for pos := range s {
		if i == n {
			return s[:pos] + "…"
		}
		i++
	}
	return s
}

// errDeclinedEarlier answers confirmations that follow a declined one.
var errDeclinedEarlier = fmt.Errorf("%w: an earlier action in this command was declined", domain.ErrDeclined)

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
