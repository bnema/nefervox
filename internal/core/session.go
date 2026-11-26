// Package core runs one dictation: record, transcribe, deliver the text. It
// depends only on ports.
package core

import (
	"context"
	"errors"
	"fmt"
	"time"

	"bnema.dev/nefervox/internal/domain"
	"bnema.dev/nefervox/internal/ports"
)

// Session wires the ports for one dictation.
type Session struct {
	Recorder    ports.Recorder
	Transcriber ports.Transcriber
	// Streamer optionally transcribes during recording; only its final is delivered.
	Streamer ports.StreamTranscriber
	Sink     ports.TextSink
	// Fallback receives the text when Sink fails, so it is never lost.
	Fallback ports.TextSink
	Overlay  ports.Overlay
	Language string
	// Timeout bounds the transcription request.
	Timeout time.Duration
	// ErrorLinger is how long an error stays on screen.
	ErrorLinger time.Duration
	// TrailingSpace appends a space so the next dictation does not stick
	// to this one.
	TrailingSpace bool
}

// Run records until a toggle command, transcribes and delivers the text. A
// cancel command or ctx ends it early. The overlay is closed on return.
func (s *Session) Run(ctx context.Context, cmds <-chan domain.Command) (err error) {
	defer func() {
		if err != nil && !errors.Is(err, domain.ErrCanceled) && !errors.Is(err, context.Canceled) {
			s.Overlay.Show(domain.View{Phase: domain.PhaseError, Message: err.Error()})
			linger(ctx, s.ErrorLinger, cmds)
		}
		err = errors.Join(err, s.Overlay.Close())
	}()

	rec, err := s.Recorder.Start(ctx)
	if err != nil {
		return fmt.Errorf("record: %w", err)
	}
	sctx, streamCancel := context.WithCancel(ctx)
	type result struct {
		text string
		err  error
	}
	var streamed chan result
	var joined chan struct{}
	if s.Streamer != nil {
		streamed = make(chan result, 1)
		joined = make(chan struct{})
		pcm := rec.PCM()
		go func() {
			defer close(joined)
			text, err := s.Streamer.Stream(sctx, pcm, s.Language, func(string) {})
			streamed <- result{text, err}
		}()
	}
	defer func() {
		streamCancel()
		if joined != nil {
			<-joined
		}
	}()
	s.Overlay.Show(domain.View{Phase: domain.PhaseRecording, Level: rec.Level, Started: time.Now()})

	audio, err := waitStop(ctx, rec, cmds, streamCancel)
	if err != nil {
		return err
	}

	stopped := time.Now()
	s.Overlay.Show(domain.View{Phase: domain.PhaseTranscribing})
	// From here a cancel command aborts the request and the typing.
	pctx, abort := context.WithCancel(ctx)
	defer abort()
	watchDone := make(chan struct{})
	defer func() { abort(); <-watchDone }()
	go func() {
		defer close(watchDone)
		for {
			select {
			case <-pctx.Done():
				return
			case c, ok := <-cmds:
				if !ok {
					return
				}
				if c == domain.CommandCancel {
					streamCancel()
					abort()
					return
				}
			}
		}
	}()
	aborted := func() bool { return pctx.Err() != nil }
	var text string
	useBlock := true
	if streamed != nil {
		timer := time.NewTimer(time.Until(stopped.Add(s.Timeout)))
		select {
		case r := <-streamed:
			text, err = r.text, r.err
			useBlock = err != nil
		case <-timer.C:
			streamCancel()
		case <-pctx.Done():
		}
		timer.Stop()
	}
	if pctx.Err() != nil {
		return domain.ErrCanceled
	}
	if useBlock {
		tctx, cancel := context.WithTimeout(pctx, TranscriptionTimeout(s.Timeout, audio))
		defer cancel()
		text, err = s.Transcriber.Transcribe(tctx, audio, s.Language)
	}
	if pctx.Err() != nil {
		return domain.ErrCanceled
	}
	if err != nil {
		return fmt.Errorf("transcribe: %w", err)
	}
	text = domain.Normalize(text)
	if text == "" {
		return domain.ErrNoSpeech
	}
	if s.TrailingSpace {
		text += " "
	}
	s.Overlay.Show(domain.View{Phase: domain.PhaseDone})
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
		return fmt.Errorf("typing failed, text copied to clipboard: %w", err)
	}
	return nil
}

// waitStop waits for the user to stop (toggle), cancel, or for the recorder
// to end on its own (time limit or failure).
func waitStop(ctx context.Context, rec ports.Recording, cmds <-chan domain.Command, cancelStream context.CancelFunc) (domain.Audio, error) {
	for {
		select {
		case <-ctx.Done():
			cancelStream()
			rec.Cancel()
			return domain.Audio{}, domain.ErrCanceled
		case c := <-cmds:
			switch c {
			case domain.CommandCancel:
				cancelStream()
				rec.Cancel()
				return domain.Audio{}, domain.ErrCanceled
			case domain.CommandToggle:
				return stop(rec)
			}
		case <-rec.Done():
			return stop(rec)
		}
	}
}

func stop(rec ports.Recording) (domain.Audio, error) {
	a, err := rec.Stop()
	if err != nil {
		return domain.Audio{}, fmt.Errorf("record: %w", err)
	}
	return a, nil
}

// linger keeps an error on screen for d, or until the next command.
func linger(ctx context.Context, d time.Duration, cmds <-chan domain.Command) {
	if d <= 0 {
		return
	}
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
	case <-cmds:
	case <-t.C:
	}
}
