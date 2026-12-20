package domain

import (
	"strings"
	"testing"
	"unicode/utf8"
)

func TestValidSessionID(t *testing.T) {
	for _, tt := range []struct {
		id   string
		want bool
	}{
		{"20261220-183000-0a1b2f", true},
		{"../x", false},
		{"20261220-183000-0A1B2F", false},
		{"20261220-183000-0a1b2", false},
		{"20261220-18300-0a1b2f", false},
		{"20261220-183000-0a1b2f\n", false},
		{"２０２６１２２０-183000-0a1b2f", false},
		{"20261220-183000-0a1b2f.jsonl", false},
	} {
		t.Run(tt.id, func(t *testing.T) {
			if got := ValidSessionID(tt.id); got != tt.want {
				t.Errorf("ValidSessionID(%q) = %t, want %t", tt.id, got, tt.want)
			}
		})
	}
}

func TestSanitizeLine(t *testing.T) {
	for _, tt := range []struct {
		name, text string
		max        int
		want       string
	}{
		{"controls and whitespace", " \tfind\r\n\x00  café\u2028\u00a0now\x1b\x7f ", 40, "find café now"},
		{"rune cap", "é界🙂a", 3, "é界🙂"},
		{"cap at separator", "abc def", 4, "abc"},
		{"only controls", "\r\t\x00", 10, ""},
		{"zero cap", "text", 0, ""},
	} {
		t.Run(tt.name, func(t *testing.T) {
			if got := SanitizeLine(tt.text, tt.max); got != tt.want {
				t.Errorf("SanitizeLine(%q, %d) = %q, want %q", tt.text, tt.max, got, tt.want)
			}
		})
	}
}

func TestRenderSessionContext(t *testing.T) {
	oldText := strings.Repeat("old ", 12) + "command"
	events := []SessionEvent{
		{Type: SessionEventTool, Tool: "orphan"},
		{Type: SessionEventCommand, Text: oldText},
		{Type: SessionEventFinish, Summary: "old summary"},
		{Type: SessionEventCommand, Text: "second\ncommand"},
		{Type: SessionEventTool, Tool: "look", Args: "{}", Result: "é\t界"},
		{Type: SessionEventFinish, Summary: "two\nlines"},
		{Type: SessionEventTitle, Title: "not rendered"},
		{Type: SessionEventCommand, Text: "third"},
		{Type: SessionEventError, ErrClass: "blocked"},
	}
	const omitted = "(earlier commands omitted)"
	const second = "> user: second command\n- look({}) → é 界\n= two lines"
	const newest = "> user: third\n! blocked"
	all := "> user: " + oldText + "\n= old summary\n" + second + "\n" + newest
	two := omitted + "\n" + second + "\n" + newest
	one := omitted + "\n" + newest
	for _, tt := range []struct {
		name   string
		events []SessionEvent
		max    int
		want   string
	}{
		{"empty", nil, 100, ""},
		{"unlimited", events, 0, all},
		{"exact full budget", events, utf8.RuneCountInString(all), all},
		{"keep newest two whole groups", events, utf8.RuneCountInString(two), two},
		{"drop whole group to fit marker", events, utf8.RuneCountInString(two) - 1, one},
		{"oversized newest group", events, len(one) - 1, omitted},
		{"marker does not fit", events, len(omitted) - 1, ""},
	} {
		t.Run(tt.name, func(t *testing.T) {
			if got := RenderSessionContext(tt.events, tt.max); got != tt.want {
				t.Errorf("RenderSessionContext(..., %d) = %q, want %q", tt.max, got, tt.want)
			}
		})
	}
}
