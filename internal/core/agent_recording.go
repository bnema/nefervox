package core

import (
	"time"

	"bnema.dev/nefervox/internal/domain"
	"bnema.dev/nefervox/internal/ports"
	"bnema.dev/zerowrap"
)

// commandRecording is scoped to one Submit. It never feeds storage errors or
// prior events back into the command.
type commandRecording struct {
	log       zerowrap.Logger
	session   ports.SessionLog
	start     time.Time
	mode      domain.CommandMode
	text      string
	continued bool
	appended  int
}

func (a *Agent) startRecording(start time.Time, mode domain.CommandMode, text string) (*commandRecording, []domain.SessionEvent) {
	if a.Sessions == nil {
		return nil, nil
	}
	r := &commandRecording{log: a.Log.WithField("component", "sessions"), start: start, mode: mode, text: text}
	_, err := a.Sessions.Prune(start, a.SessionRetention)
	r.warn("prune", err)
	session, prior, err := a.Sessions.Open(start, mode, a.SessionGap)
	if err != nil {
		r.warn("open", err)
		return r, nil
	}
	r.session, r.continued = session, len(prior) > 0
	r.write(domain.SessionEvent{Type: domain.SessionEventCommand, At: start, Text: text})
	return r, prior
}

func (r *commandRecording) warn(op string, err error) {
	if err != nil {
		r.log.Warn().Str("op", op).Str("err_class", recordingErrorClass(err)).Msg("session store error")
	}
}

func recordingErrorClass(err error) string {
	if class := domain.KnownErrorClass(err); class != "" {
		return class
	}
	return domain.ErrorClass(err)
}

func (r *commandRecording) append(event domain.SessionEvent) {
	event.At = r.start.Add(time.Since(r.start))
	r.write(event)
}

func (r *commandRecording) write(event domain.SessionEvent) {
	if r.session == nil {
		return
	}
	event.Mode = r.mode
	if err := r.session.Append(event); err != nil {
		r.warn("append", err)
	} else {
		r.appended++
	}
}

func (r *commandRecording) finish(result domain.CommandResult, commandErr error) {
	var id string
	state := "unavailable"
	if r.session != nil {
		id = r.session.ID()
		state = "new"
		if r.continued {
			state = "continued"
		}
		title := result.Title
		if commandErr != nil {
			r.append(domain.SessionEvent{Type: domain.SessionEventError, ErrClass: recordingErrorClass(commandErr)})
		} else {
			r.append(domain.SessionEvent{Type: domain.SessionEventFinish, Summary: result.Summary})
		}
		if commandErr != nil || title == "" {
			title = domain.SanitizeLine(r.text, 60)
		}
		r.append(domain.SessionEvent{Type: domain.SessionEventTitle, Title: title})
		r.warn("close", r.session.Close())
	}
	r.log.Info().Str("session_id", id).Str("state", state).Int("events_appended", r.appended).Msg("session recording")
}
