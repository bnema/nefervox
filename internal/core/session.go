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
	Sink        ports.TextSink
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
			s.Overlay.Show(domain.View{Phase: domain.PhaseError, Message: short(err)})
			sleep(ctx, s.ErrorLinger)
		}
		err = errors.Join(err, s.Overlay.Close())
	}()

	rec, err := s.Recorder.Start(ctx)
	if err != nil {
		return fmt.Errorf("record: %w", err)
	}
	s.Overlay.Show(domain.View{Phase: domain.PhaseRecording, Level: rec.Level, Started: time.Now()})

	audio, err := waitStop(ctx, rec, cmds)
	if err != nil {
		return err
	}

	s.Overlay.Show(domain.View{Phase: domain.PhaseTranscribing})
	tctx, cancel := context.WithTimeout(ctx, s.Timeout)
	defer cancel()
	go func() { // a cancel command aborts the request
		for {
			select {
			case <-tctx.Done():
				return
			case c := <-cmds:
				if c == domain.CommandCancel {
					cancel()
					return
				}
			}
		}
	}()
	text, err := s.Transcriber.Transcribe(tctx, audio, s.Language)
	if err != nil {
		if ctx.Err() == nil && errors.Is(err, context.Canceled) {
			return domain.ErrCanceled
		}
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
	if err := s.Sink.Insert(ctx, text); err != nil {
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
func waitStop(ctx context.Context, rec ports.Recording, cmds <-chan domain.Command) (domain.Audio, error) {
	for {
		select {
		case <-ctx.Done():
			rec.Cancel()
			return domain.Audio{}, ctx.Err()
		case c := <-cmds:
			switch c {
			case domain.CommandCancel:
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

// short keeps an error message to one overlay line.
func short(err error) string {
	msg := err.Error()
	if r := []rune(msg); len(r) > 72 {
		msg = string(r[:71]) + "…"
	}
	return msg
}

func sleep(ctx context.Context, d time.Duration) {
	if d <= 0 {
		return
	}
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
	case <-t.C:
	}
}
