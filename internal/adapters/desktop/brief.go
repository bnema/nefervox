package desktop

import (
	"fmt"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"
)

const maxBriefBytes = 4 << 10
const maxAppIDRunes = 48

func brief(m model, note string) string {
	var b strings.Builder
	b.WriteString("Desktop state.\n")
	b.WriteString(note)
	b.WriteString("Screens:\n")
	focused := m.FocusedOutput()
	for _, o := range m.Outputs {
		line := outputLine(o, focused)
		if b.Len()+len(line) > maxBriefBytes/2 {
			b.WriteString("- more screens not listed\n")
			break
		}
		b.WriteString(line)
	}
	if len(m.Windows) == 0 {
		b.WriteString("Windows: none\n")
		return b.String()
	}
	b.WriteString("Windows (id, app, title, screen, state):\n")
	reserve := len("+ more windows\n") + len(strconv.Itoa(len(m.Windows)))
	for i, w := range m.Windows {
		line := "- " + windowSummary(w) + "\n"
		if b.Len()+len(line)+reserve > maxBriefBytes {
			fmt.Fprintf(&b, "+%d more windows\n", len(m.Windows)-i)
			break
		}
		b.WriteString(line)
	}
	return b.String()
}

func outputLine(o outInfo, focused string) string {
	var b strings.Builder
	b.WriteString("- " + cleanText(o.Name, 32))
	if o.Name == focused {
		b.WriteString(", focused")
	}
	b.WriteString(": workspaces ")
	if len(o.Workspaces) == 0 {
		b.WriteString("unknown")
	}
	for i, w := range o.Workspaces {
		if i > 0 {
			b.WriteString(", ")
		}
		n := strconv.Itoa(w.Number)
		if name := cleanText(w.Name, 32); name != "" && name != n {
			fmt.Fprintf(&b, "%s(%s)", name, n)
		} else {
			b.WriteString(n)
		}
		if w.Active {
			b.WriteString(" (active)")
		}
		if b.Len() > maxBriefBytes/2 {
			break
		}
	}
	b.WriteByte('\n')
	return b.String()
}

func windowSummary(w winInfo) string {
	screen := "unknown"
	if len(w.Outputs) > 0 {
		screen = cleanText(w.Outputs[len(w.Outputs)-1], 32)
	}
	s := fmt.Sprintf("%d %q %q, %s", w.ID, cleanText(w.AppID, maxAppIDRunes), cleanText(w.Title, 80), screen)
	if w.Activated {
		s += ", focused"
	}
	if w.Fullscreen {
		s += ", fullscreen"
	}
	return s
}

func modelOutput(m model, name string) (outInfo, bool) {
	for _, o := range m.Outputs {
		if o.Name == name {
			return o, true
		}
	}
	return outInfo{}, false
}

func activeWorkspace(m model, output string) (wsInfo, bool) {
	o, _ := modelOutput(m, output)
	for _, w := range o.Workspaces {
		if w.Active {
			return w, true
		}
	}
	return wsInfo{}, false
}

// cleanText drops control and format runes and caps s at max runes, so text
// chosen by clients cannot break the brief's lines.
func cleanText(s string, max int) string {
	if utf8.RuneCountInString(s) <= max && !strings.ContainsFunc(s, unsafeRune) {
		return s
	}
	var b strings.Builder
	n := 0
	for _, r := range s {
		if unsafeRune(r) {
			continue
		}
		if n == max {
			b.WriteString("…")
			break
		}
		b.WriteRune(r)
		n++
	}
	return b.String()
}

func unsafeRune(r rune) bool {
	return r == utf8.RuneError || unicode.IsControl(r) || unicode.Is(unicode.Cf, r)
}
