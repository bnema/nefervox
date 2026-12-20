package domain

import (
	"regexp"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

type SessionEventType string

const (
	SessionEventCommand SessionEventType = "command"
	SessionEventTool    SessionEventType = "tool"
	SessionEventFinish  SessionEventType = "finish"
	SessionEventTitle   SessionEventType = "title"
	SessionEventError   SessionEventType = "error"
)

type SessionEvent struct {
	Type                                               SessionEventType
	At                                                 time.Time
	Mode                                               CommandMode
	Text, Tool, Args, Result, Summary, Title, ErrClass string
	IsError                                            bool
}

type SessionInfo struct {
	ID            string
	Mode          CommandMode
	Started, Last time.Time
	Title         string
	Commands      int
}

var sessionIDPattern = regexp.MustCompile(`^\d{8}-\d{6}-[0-9a-f]{6}$`)

func ValidSessionID(id string) bool { return sessionIDPattern.MatchString(id) }

// SanitizeLine folds whitespace and controls into single spaces and limits the
// result to max runes. A nonpositive max returns an empty string.
func SanitizeLine(s string, max int) string {
	if max <= 0 {
		return ""
	}
	return sanitizeLine(s, max)
}

func sanitizeLine(s string, max int) string {
	var line strings.Builder
	space := false
	for _, r := range s {
		if unicode.IsSpace(r) || unicode.IsControl(r) {
			space = line.Len() > 0
			continue
		}
		if max == 0 || (space && max == 1) {
			break
		}
		if space {
			line.WriteByte(' ')
			max--
			space = false
		}
		line.WriteRune(r)
		max--
	}
	return line.String()
}

// RenderSessionContext renders events in log order, keeping the newest suffix
// of whole command groups that fits. A nonpositive maxRunes is unlimited.
func RenderSessionContext(events []SessionEvent, maxRunes int) string {
	var groups []string
	var group strings.Builder
	line := func(s string) string { return sanitizeLine(s, -1) }
	for _, event := range events {
		if event.Type == SessionEventCommand {
			if group.Len() > 0 {
				groups = append(groups, group.String())
				group.Reset()
			}
			group.WriteString("> user: " + line(event.Text))
		} else if group.Len() > 0 {
			switch event.Type {
			case SessionEventTool:
				group.WriteString("\n- " + line(event.Tool) + "(" + line(event.Args) + ") → " + line(event.Result))
			case SessionEventFinish:
				group.WriteString("\n= " + line(event.Summary))
			case SessionEventError:
				group.WriteString("\n! " + line(event.ErrClass))
			}
		}
	}
	if group.Len() > 0 {
		groups = append(groups, group.String())
	}
	if maxRunes <= 0 || len(groups) == 0 {
		return strings.Join(groups, "\n")
	}

	total := len(groups) - 1 // separators
	for _, group := range groups {
		total += utf8.RuneCountInString(group)
	}
	if total <= maxRunes {
		return strings.Join(groups, "\n")
	}

	const omitted = "(earlier commands omitted)"
	if maxRunes < len(omitted) {
		return ""
	}
	used := len(omitted)
	first := len(groups)
	for first > 0 {
		size := 1 + utf8.RuneCountInString(groups[first-1])
		if size > maxRunes-used {
			break
		}
		used += size
		first--
	}
	if first == len(groups) {
		return omitted
	}
	return omitted + "\n" + strings.Join(groups[first:], "\n")
}
