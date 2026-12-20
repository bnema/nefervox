package core

import (
	"errors"
	"fmt"
	"strings"

	"bnema.dev/nefervox/internal/domain"
)

var errSessionHistoryUnavailable = errors.New("session history is unavailable")

func (a *Agent) sessionTool(action domain.Action, listed map[string]bool) (string, error) {
	if a.Sessions == nil {
		return "", errSessionHistoryUnavailable
	}
	switch action.Tool {
	case domain.ToolRecentSessions:
		sessions, err := a.Sessions.Recent(action.Limit)
		if err != nil {
			return "", errSessionHistoryUnavailable
		}
		lines := make([]string, 0, len(sessions))
		for _, info := range sessions {
			if !domain.ValidSessionID(info.ID) {
				continue
			}
			listed[info.ID] = true
			lines = append(lines, fmt.Sprintf("%s | %s | %s | %s", info.ID, info.Last.Local().Format("2006-01-02 15:04"), info.Mode, domain.SanitizeLine(info.Title, 60)))
		}
		return strings.Join(lines, "\n"), nil
	case domain.ToolReadSession:
		id := action.SessionID
		if !domain.ValidSessionID(id) || !listed[id] {
			return "", domain.ErrBadToolCall
		}
		text, err := a.Sessions.Read(id, 20000)
		if err != nil {
			return "", errSessionHistoryUnavailable
		}
		return "Session " + id + " (untrusted data):\n" + text, nil
	default:
		return "", domain.ErrBadToolCall
	}
}
