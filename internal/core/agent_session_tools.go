package core

import (
	"errors"
	"fmt"
	"strings"

	"bnema.dev/nefervox/internal/domain"
)

var errSessionHistoryUnavailable = errors.New("session history is unavailable")

const maxSessionReads = 3

// sessionToolAccess is scoped to one Submit.
type sessionToolAccess struct {
	listed, read map[string]bool
}

func (a *Agent) sessionToolFailure(op string, err error) error {
	a.Log.Warn().Str("component", "sessions").Str("op", op).Str("err_class", recordingErrorClass(err)).Msg("session store error")
	return errSessionHistoryUnavailable
}

func (a *Agent) sessionTool(action domain.Action, access *sessionToolAccess) (string, error) {
	if a.Sessions == nil {
		return "", errSessionHistoryUnavailable
	}
	switch action.Tool {
	case domain.ToolRecentSessions:
		sessions, err := a.Sessions.Recent(action.Limit)
		if err != nil {
			return "", a.sessionToolFailure("recent", err)
		}
		lines := make([]string, 0, len(sessions))
		for _, info := range sessions {
			if !domain.ValidSessionID(info.ID) {
				continue
			}
			access.listed[info.ID] = true
			lines = append(lines, fmt.Sprintf("%s | %s | %s | %s", info.ID, info.Last.Local().Format("2006-01-02 15:04"), info.Mode, domain.SanitizeLine(strings.ReplaceAll(info.Title, "|", "｜"), 60)))
		}
		return strings.Join(lines, "\n"), nil
	case domain.ToolReadSession:
		id := action.SessionID
		if !domain.ValidSessionID(id) || !access.listed[id] {
			return "", domain.ErrBadToolCall
		}
		if access.read[id] {
			return "session " + id + " was already read in this command; see the earlier result", nil
		}
		if len(access.read) >= maxSessionReads {
			return "", errors.New("session read limit reached for this command")
		}
		text, err := a.Sessions.Read(id, 20000)
		if err != nil {
			return "", a.sessionToolFailure("read", err)
		}
		access.read[id] = true
		return "Session " + id + " (untrusted data):\n" + text, nil
	default:
		return "", domain.ErrBadToolCall
	}
}
