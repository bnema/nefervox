// Package core runs one dictation: record, transcribe, deliver the text. It
// depends only on ports.
package core

import (
	"context"
	"errors"
	"fmt"
	"io"
	"sync/atomic"
	"time"
	"unicode/utf8"

	"bnema.dev/zerowrap"

	"bnema.dev/nefervox/internal/domain"
	"bnema.dev/nefervox/internal/ports"
)

// Kind is what a session does with the transcript.
type Kind uint8

const (
	// KindDictation types the transcript. It is the zero value.
	KindDictation Kind = iota
	// KindCommand submits the transcript to Command. Its key presses cycle
	// the command mode (see domain.PressCycle).
	KindCommand
)

// Session wires the ports for one dictation or command.
type Session struct {
	Recorder    ports.Recorder
	Transcriber ports.Transcriber
	// Streamer optionally transcribes during recording.
	Streamer ports.StreamTranscriber
	// Live optionally types streaming updates; ignored without Streamer.
	Live ports.LiveSink
	// TypeDelay is the per-key delay of Live; it sizes the cancel erase bound.
	TypeDelay time.Duration
	Focus     ports.FocusWatcher
	Sink      ports.TextSink
	// Fallback receives the text when Sink fails, so it is never lost.
	Fallback ports.TextSink
	Overlay  ports.Overlay
	Language string
	// Timeout is the minimum transcription time (see TranscriptionTimeout); it
	// also bounds the wait for a streamed final after Stop.
	Timeout time.Duration
	// SpeechProvider identifies the configured login for speech failures.
	SpeechProvider string
	// TrailingSpace appends a space so the next dictation does not stick
	// to this one.
	TrailingSpace bool

	// Kind selects dictation (default) or command behavior. The fields below
	// apply to KindCommand only; a command session never uses Sink, Fallback,
	// Live or the clipboard.
	Kind Kind
	// Mode is the initial command mode; ModeNone means domain.DefaultCommandMode.
	Mode domain.CommandMode
	// Window is the press window; 0 means domain.DefaultCommandWindow.
	Window time.Duration
	// Modes saves the mode on the finish press; optional.
	Modes ports.ModeStore
	// Command receives the transcript.
	Command ports.CommandSink
	// ConfirmTimeout bounds a confirmation prompt; zero uses 15 seconds.
	ConfirmTimeout time.Duration
	// DesktopHighlight is the independent hold for a successful desktop command.
	DesktopHighlight time.Duration
	// Log receives save failures and ignored presses; the zero Logger discards.
	Log zerowrap.Logger

	// Start is when the first press arrived, the start of the press cycle.
	// Zero means the start of Run.
	Start time.Time

	stats        Stats
	nextPress    *domain.Press
	confirmation atomic.Pointer[confirmation]
}

// Stats describes the last Run with durations and counts, never text.
type Stats struct {
	// FirstText is from recording start to the first non-blank interim; 0 if none.
	FirstText time.Duration
	// StopToFinal is from the stop decision (toggle or recorder end, before
	// the recording is finalized) to the delivery of non-empty text, typed or
	// copied to the clipboard fallback. It is 0 if nothing was delivered or
	// the final text is empty.
	StopToFinal time.Duration
	// Source is "stream" or "block": the path that produced the final text.
	// It is empty when transcription failed or Run ended before it.
	Source string
	// Fallback is why a stream fell back to block: "timeout" (no final in
	// time), "error" (the stream failed, including a close before audio
	// EOF reported as an error) or "early" (the stream succeeded before
	// audio EOF).
	Fallback string
	// Skipped counts interims over the backspace cap; MaxBackspaces is the
	// largest backspace count an interim requested. InterimBackspaces sums
	// the backspaces of the interim Sets that completed without error.
	Skipped, MaxBackspaces, InterimBackspaces int
	// The planned final live edit, computed before its Set; it may not be
	// applied if that Set fails or focus is lost. Runes typed before it,
	// final runes, their common prefix, their common suffix after that
	// prefix, and the backspaces and runes it types. The changed region is
	// TypedRunes-PrefixRunes-SuffixRunes runes replaced by
	// FinalRunes-PrefixRunes-SuffixRunes.
	TypedRunes, FinalRunes, PrefixRunes, SuffixRunes, FinalBackspaces, FinalInsertRunes int
}

// Stats returns the stats of the last Run. It is valid once Run has returned.
func (s *Session) Stats() Stats { return s.stats }

// NextPress returns the press received while draining the last Run, if any.
func (s *Session) NextPress() *domain.Press { return s.nextPress }

// Run records until the stop command (a toggle for a dictation, the finish
// press for a command) or the recorder ends, transcribes, then delivers the
// text: typed for a dictation, submitted to Command for a command. A cancel
// command or ctx ends it early. The overlay is closed on return.
func (s *Session) Run(ctx context.Context, cmds <-chan domain.Press) (err error) {
	s.stats = Stats{}
	s.nextPress = nil
	start := s.Start
	if start.IsZero() {
		start = time.Now()
	}
	var highlightUntil time.Time
	defer func() {
		canceled := errors.Is(err, domain.ErrCanceled) || errors.Is(err, context.Canceled)
		if err != nil && !canceled {
			msg := err.Error()
			if s.Kind == KindCommand {
				err = domain.WithCommandLoginProvider(err, s.SpeechProvider)
				msg = domain.CommandErrorMessage(err)
			}
			s.Overlay.Show(domain.View{Phase: domain.PhaseError, Message: msg})
		}
		if !canceled {
			s.nextPress, _ = waitOverlayDrain(ctx, s.Overlay, cmds, highlightUntil)
		}
		err = errors.Join(err, s.Overlay.Close())
	}()

	sctx, streamCancel := context.WithCancel(ctx)
	defer streamCancel()
	var live *liveTyper
	command := s.Kind == KindCommand
	if s.Live != nil && s.Streamer != nil && !command {
		if text, openErr := s.Live.Open(ctx); openErr == nil {
			live = newLiveTyper(ctx, text, s.TypeDelay)
		}
	}
	if live != nil && s.Focus != nil {
		// Observation outlives streaming, including block fallback and erase.
		// The focus adapter signals Changed on lost observation (dispatch/cleanup failure).
		focusCtx, cancelFocus := context.WithCancel(ctx)
		defer cancelFocus()
		watch, watchErr := s.Focus.Watch(focusCtx)
		if watchErr != nil {
			// Without focus observation the dictation goes on final-only; a
			// failed close is reported, not a reason to drop the recording.
			if closeErr := live.close(ctx, false); closeErr != nil {
				defer func() { err = errors.Join(err, closeErr) }()
			}
			live = nil
		} else {
			live.mu.Lock()
			live.changed = watch.Changed()
			live.mu.Unlock()
			stopFocus := make(chan struct{})
			focusDone := make(chan struct{})
			go func() {
				defer close(focusDone)
				select {
				case <-watch.Changed():
					live.focusLost()
				case <-stopFocus:
				}
			}()
			defer func() { close(stopFocus); <-focusDone; err = errors.Join(err, watch.Close()) }()
		}
	}
	var started time.Time
	if live != nil {
		defer func() {
			err = errors.Join(err, live.close(ctx, errors.Is(err, domain.ErrCanceled)))
			// The worker is joined: no interim can change the counts now.
			c, first := live.counts()
			s.stats.Skipped, s.stats.MaxBackspaces, s.stats.InterimBackspaces = c.skipped, c.maxBackspaces, c.interimBackspaces
			s.stats.TypedRunes, s.stats.FinalRunes = c.typedRunes, c.finalRunes
			s.stats.PrefixRunes, s.stats.SuffixRunes = c.prefixRunes, c.suffixRunes
			s.stats.FinalBackspaces, s.stats.FinalInsertRunes = c.finalBackspaces, c.inserted
			if !first.IsZero() {
				s.stats.FirstText = first.Sub(started)
			}
		}()
	}
	rec, err := s.Recorder.Start(ctx)
	if err != nil {
		return fmt.Errorf("record: %w", err)
	}
	started = time.Now()
	type result struct {
		text  string
		err   error
		early bool
	}
	var streamed chan result
	var joined chan struct{}
	if s.Streamer != nil {
		streamed = make(chan result, 1)
		joined = make(chan struct{})
		pcm := &eofReader{Reader: rec.PCM()}
		go func() {
			defer close(joined)
			update := func(string) {}
			if live != nil {
				update = live.update
			}
			text, err := s.Streamer.Stream(sctx, pcm, s.Language, update)
			streamed <- result{text: text, err: err, early: !pcm.eof.Load()}
		}()
	}
	defer func() {
		streamCancel()
		if joined != nil {
			<-joined
		}
	}()
	view := domain.View{Phase: domain.PhaseRecording, Level: rec.Level, Started: time.Now()}
	var cycle *domain.PressCycle
	if command {
		mode := s.Mode
		if mode == domain.ModeNone {
			mode = domain.DefaultCommandMode
		}
		cycle = domain.NewPressCycle(mode, start, s.Window)
		view.Mode = mode
	}
	s.Overlay.Show(view)
	// saveMode keeps the mode that was used, even if the rest fails; a save
	// error is logged and never fatal. It runs once per session.
	modeSaved := false
	saveMode := func(m domain.CommandMode) {
		if modeSaved || s.Modes == nil {
			return
		}
		modeSaved = true
		if err := s.Modes.Save(m); err != nil {
			s.Log.Warn().Str("err", domain.ErrorClass(err)).Msg("command mode not saved")
		}
	}
	// onCmd reports whether a command stops the recording. Cancel is handled
	// by waitStop.
	onCmd := func(p domain.Press) bool {
		if !command {
			if p.Cmd == domain.CommandPress {
				s.Log.Debug().Msg("command press ignored during a dictation")
			}
			return p.Cmd == domain.CommandToggle
		}
		if p.Cmd != domain.CommandPress {
			s.Log.Debug().Msg("toggle ignored during a command session")
			return false
		}
		r := cycle.Press(p.At)
		switch r.Kind {
		case domain.PressToggled:
			view.Mode = r.Mode
			s.Overlay.Show(view)
		case domain.PressFinish:
			saveMode(r.Mode)
			return true
		}
		return false
	}

	cancelCapture := func() {
		streamCancel()
		if live != nil {
			live.cancel()
		}
	}
	audio, decided, err := waitStop(ctx, rec, cmds, cancelCapture, onCmd)
	if err != nil {
		if s.Streamer != nil && ctx.Err() != nil {
			return domain.ErrCanceled
		}
		return err
	}

	if command {
		// A stop without a finish press (time limit, recorder end) used the
		// mode too.
		saveMode(cycle.Mode())
	}
	// The stream deadline counts from the finalized recording.
	stopped := time.Now()
	s.Overlay.Show(domain.View{Phase: domain.PhaseTranscribing})
	// Run owns commands until delivery, so buffered finals cannot race a
	// separate command watcher. Only Insert needs a concurrent watcher.
	pctx, abort := context.WithCancel(ctx)
	defer abort()
	aborted := func() bool { return ctx.Err() == nil && pctx.Err() != nil }
	canceled := func() error {
		cancelCapture()
		abort()
		if s.Streamer == nil && ctx.Err() != nil {
			return fmt.Errorf("transcribe: %w", ctx.Err())
		}
		return domain.ErrCanceled
	}
	resolvePending := func() error {
		for {
			select {
			case c, ok := <-cmds:
				if !ok {
					cmds = nil
					return nil
				}
				if c.Cmd == domain.CommandCancel {
					return canceled()
				}
			default:
				if s.Streamer != nil && ctx.Err() != nil {
					return canceled()
				}
				return nil
			}
		}
	}
	await := func(results <-chan result, timeout <-chan time.Time) (result, bool) {
		for {
			select {
			case r := <-results:
				return r, true
			case <-timeout:
				return result{}, false
			case <-ctx.Done():
				return result{err: canceled()}, true
			case c, ok := <-cmds:
				if !ok {
					cmds = nil
					continue
				}
				if c.Cmd == domain.CommandCancel {
					return result{err: canceled()}, true
				}
			}
		}
	}
	var text string
	useBlock := true
	if streamed != nil {
		timer := time.NewTimer(time.Until(stopped.Add(s.Timeout)))
		r, received := await(streamed, timer.C)
		timer.Stop()
		if err := resolvePending(); err != nil {
			return err
		}
		text, err = r.text, r.err
		useBlock = !received || r.early || err != nil
		switch {
		case !received:
			s.stats.Fallback = "timeout"
		case err != nil:
			s.stats.Fallback = "error"
		case r.early:
			s.stats.Fallback = "early"
		}
		if useBlock {
			streamCancel()
		}
	}
	if pctx.Err() != nil {
		return canceled()
	}
	if useBlock {
		tctx, cancel := context.WithTimeout(pctx, TranscriptionTimeout(s.Timeout, audio))
		defer cancel()
		results := make(chan result, 1)
		done := make(chan struct{})
		go func() {
			defer close(done)
			text, err := s.Transcriber.Transcribe(tctx, audio, s.Language)
			results <- result{text: text, err: err}
		}()
		r, _ := await(results, nil)
		cancel()
		<-done
		text, err = r.text, r.err
	}
	if err := resolvePending(); err != nil {
		return err
	}
	if err != nil {
		return fmt.Errorf("transcribe: %w", err)
	}
	s.stats.Source = "stream"
	if useBlock {
		s.stats.Source = "block"
	}
	text = domain.Normalize(text)
	empty := text == ""
	if empty && live == nil {
		return domain.ErrNoSpeech
	}
	if s.TrailingSpace && !empty && !command {
		text += " "
	}
	if live == nil && !command {
		s.Overlay.Show(domain.View{Phase: domain.PhaseDone})
	}
	if err := resolvePending(); err != nil {
		return err
	}
	var confirmPress chan time.Time
	if command {
		confirmPress = make(chan time.Time, 1)
	}
	watchDone := make(chan struct{})
	watchCtx, stopWatch := context.WithCancel(pctx)
	defer func() { stopWatch(); abort(); <-watchDone }()
	go func() {
		defer close(watchDone)
		for {
			select {
			case <-watchCtx.Done():
				return
			case c, ok := <-cmds:
				if !ok {
					return
				}
				if c.Cmd == domain.CommandCancel {
					cancelCapture()
					abort()
					return
				}
				if c.Cmd == domain.CommandPress && confirmPress != nil {
					select {
					case confirmPress <- c.At:
					default:
					}
				}
			}
		}
	}()
	if live != nil {
		// Delivery is recorded before the cancellation checks below.
		lerr := live.final(pctx, text)
		if lerr == nil && !empty {
			s.stats.StopToFinal = time.Since(decided)
		}
		if pctx.Err() != nil {
			return domain.ErrCanceled
		}
		if lerr != nil {
			if s.Fallback == nil {
				return fmt.Errorf("insert: %w", lerr)
			}
			ferr := s.Fallback.Insert(pctx, text)
			if ferr == nil && !empty {
				s.stats.StopToFinal = time.Since(decided)
			}
			stopWatch()
			<-watchDone
			if err := resolvePending(); err != nil {
				return err
			}
			if pctx.Err() != nil {
				return domain.ErrCanceled
			}
			if ferr != nil {
				return errors.Join(fmt.Errorf("insert: %w", lerr), fmt.Errorf("fallback: %w", ferr))
			}
			if errors.Is(lerr, errFocusChanged) {
				return fmt.Errorf("focus changed, text copied to clipboard: %w", lerr)
			}
			return fmt.Errorf("typing failed, text copied to clipboard: %w", lerr)
		}
		if empty {
			return domain.ErrNoSpeech
		}
		s.Overlay.Show(domain.View{Phase: domain.PhaseDone})
		return nil
	}
	if command {
		// Defensive: the watcher goroutine above aborts pctx on a cancel
		// command that arrived after resolvePending drained the channel.
		// Nothing runs between that point and here that a test could use to
		// reach this check deterministically, so it has no test of its own.
		if pctx.Err() != nil {
			return canceled()
		}
		s.Overlay.Show(domain.View{Phase: domain.PhaseWorking})
		s.confirmation.Store(&confirmation{ctx: pctx, press: confirmPress})
		mode := cycle.Mode()
		res, err := s.Command.Submit(pctx, mode, text)
		s.confirmation.Store(nil)
		if aborted() {
			return domain.ErrCanceled
		}
		if err != nil {
			return err
		}
		if mode == domain.ModeDesktop && s.DesktopHighlight > 0 {
			highlightUntil = time.Now().Add(s.DesktopHighlight)
		}
		s.stats.StopToFinal = time.Since(decided)
		stopWatch()
		<-watchDone // Hand key presses back to drain before showing the summary.
		s.Overlay.Show(domain.View{Phase: domain.PhaseDone, Message: res.Summary, Report: res.Report})
		return nil
	}
	if err := s.Sink.Insert(pctx, text); err != nil {
		if aborted() {
			return domain.ErrCanceled
		}
		if s.Fallback == nil {
			return fmt.Errorf("insert: %w", err)
		}
		if ferr := s.Fallback.Insert(ctx, text); ferr != nil {
			return errors.Join(fmt.Errorf("insert: %w", err), fmt.Errorf("fallback: %w", ferr))
		}
		s.stats.StopToFinal = time.Since(decided)
		return fmt.Errorf("typing failed, text copied to clipboard: %w", err)
	}
	s.stats.StopToFinal = time.Since(decided)
	return nil
}

// confirmGrace ignores presses right after the prompt appears: a press that
// was meant for something else (a double tap, a press released late) must
// not confirm an action the user has not had time to read.
//
// Press times are not read from the wire: the control server stamps each
// accepted connection with time.Now, in this process. The comparison with
// the prompt start therefore uses the monotonic clock, and a wall-clock step
// during a prompt moves neither the grace nor the timeout. A Press built
// without a monotonic reading would fall back to the wall clock.
const confirmGrace = 200 * time.Millisecond

type confirmation struct {
	ctx   context.Context
	press <-chan time.Time
}

var _ ports.Confirmer = (*Session)(nil)

// Confirm is called synchronously by the command sink during Submit.
func (s *Session) Confirm(ctx context.Context, req domain.ConfirmRequest) (approved bool, err error) {
	active := s.confirmation.Load()
	if active == nil {
		return false, nil
	}
	if err := ctx.Err(); err != nil {
		return false, err
	}
	if err := active.ctx.Err(); err != nil {
		return false, err
	}
	// The queue holds at most one press. Check timestamps too, since the
	// watcher may not yet have forwarded a press received before the prompt.
	select {
	case <-active.press:
	default:
	}
	started := time.Now()
	s.Overlay.Show(domain.View{Phase: domain.PhaseConfirm, Message: req.Prompt, Question: req.Question})
	timedOut := false
	defer func() {
		message := "Declined"
		switch {
		case approved:
			message = "Confirmed"
		case timedOut || errors.Is(err, context.DeadlineExceeded):
			message = "Timed out"
		case err != nil:
			message = "Canceled"
		}
		s.Overlay.Show(domain.View{Phase: domain.PhaseWorking, Message: message})
	}()
	d := s.ConfirmTimeout
	if req.Question {
		d = 30 * time.Second
	} else if d == 0 {
		d = 15 * time.Second
	}
	deadline := started.Add(d)
	timer := time.NewTimer(time.Until(deadline))
	defer timer.Stop()
	for {
		select {
		case <-ctx.Done():
			return false, ctx.Err()
		case <-active.ctx.Done():
			return false, active.ctx.Err()
		case <-timer.C:
			timedOut = true
			if req.Question {
				return false, domain.ErrQuestionTimedOut
			}
			return false, nil
		case at := <-active.press:
			if err := ctx.Err(); err != nil {
				return false, err
			}
			if err := active.ctx.Err(); err != nil {
				return false, err
			}
			if !at.Before(started.Add(confirmGrace)) && at.Before(deadline) {
				return true, nil
			}
		}
	}
}

// waitStop waits for a command that stops the recording (onCmd returns true),
// cancel, or for the recorder to end on its own (time limit or failure). It
// also returns when the stop was decided, before the recording is finalized.
func waitStop(ctx context.Context, rec ports.Recording, cmds <-chan domain.Press, cancelStream context.CancelFunc, onCmd func(domain.Press) bool) (domain.Audio, time.Time, error) {
	for {
		select {
		case <-ctx.Done():
			cancelStream()
			rec.Cancel()
			return domain.Audio{}, time.Time{}, ctx.Err()
		case c := <-cmds:
			if c.Cmd == domain.CommandCancel {
				cancelStream()
				rec.Cancel()
				return domain.Audio{}, time.Time{}, domain.ErrCanceled
			}
			if onCmd(c) {
				return stop(rec)
			}
		case <-rec.Done():
			return stop(rec)
		}
	}
}

func stop(rec ports.Recording) (domain.Audio, time.Time, error) {
	decided := time.Now()
	a, err := rec.Stop()
	if err != nil {
		return domain.Audio{}, decided, fmt.Errorf("record: %w", err)
	}
	return a, decided, nil
}

// ErrorDisplayDuration gives the user time to read an error, allowing
// roughly one second per 25 runes within a four- to fifteen-second window.
func ErrorDisplayDuration(message string) time.Duration {
	return time.Duration(min(375, max(100, utf8.RuneCountInString(message)))) * (time.Second / 25)
}

// WaitOverlayDrain lets the overlay finish presenting messages, bounded even
// when hover prevents expiry. A new press or canceled context dismisses it.
func WaitOverlayDrain(ctx context.Context, overlay ports.Overlay, cmds <-chan domain.Press, highlightUntil time.Time) *domain.Press {
	next, canceled := waitOverlayDrain(ctx, overlay, cmds, highlightUntil)
	if canceled {
		_ = overlay.Close()
	}
	return next
}

// Session.Run owns Close and joins its error, including on a drain cancel.
func waitOverlayDrain(ctx context.Context, overlay ports.Overlay, cmds <-chan domain.Press, highlightUntil time.Time) (*domain.Press, bool) {
	if ctx.Err() != nil {
		return nil, false
	}
	const normalCap, reportCap = 60 * time.Second, 30 * time.Minute
	started := time.Now()
	timer := time.NewTimer(normalCap)
	defer timer.Stop()
	drain, capC := overlay.Drain(), timer.C
	extended := false
	var highlight <-chan time.Time
	if remaining := time.Until(highlightUntil); remaining > 0 {
		hold := time.NewTimer(remaining)
		defer hold.Stop()
		highlight = hold.C
	}
	classify := func(press domain.Press) (*domain.Press, bool) {
		switch press.Cmd {
		case domain.CommandCancel:
			return nil, true
		case domain.CommandPress, domain.CommandToggle:
			if ctx.Err() == nil {
				return &press, false
			}
		}
		return nil, false
	}
	for capC != nil || highlight != nil {
		select {
		case <-ctx.Done():
			return nil, false
		case press, ok := <-cmds:
			if !ok {
				cmds = nil
				continue
			}
			if next, canceled := classify(press); next != nil || canceled {
				return next, canceled
			}
		case <-drain:
			drain, capC = nil, nil
		case <-capC:
			if !extended && overlay.Reporting() {
				extended = true
				timer.Reset(time.Until(started.Add(reportCap)))
			} else {
				drain, capC = nil, nil
			}
		case <-highlight:
			highlight = nil
		}
	}
	// A ready drain or timer can win the select over an already queued press.
	if ctx.Err() == nil {
		select {
		case press, ok := <-cmds:
			if ok {
				return classify(press)
			}
		default:
		}
	}
	return nil, false
}

// eofReader records consumption of the entire capture, not merely a request
// to stop it. A remote close before EOF cannot cover the full WAV.
type eofReader struct {
	io.Reader
	eof atomic.Bool
}

func (r *eofReader) Read(p []byte) (int, error) {
	n, err := r.Reader.Read(p)
	if err == io.EOF {
		r.eof.Store(true)
	}
	return n, err
}
