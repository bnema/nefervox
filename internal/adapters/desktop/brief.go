package desktop

import (
	"math"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	"bnema.dev/libnefer/control"

	"bnema.dev/nefervox/internal/domain"
)

// maxBriefBytes bounds the desktop brief sent with the first model message.
const maxBriefBytes = 4 << 10

// maxAppIDRunes bounds one app ID in the brief; the client chooses it.
const maxAppIDRunes = 48

// brief describes the outputs, their shown workspaces and the windows in at
// most maxBriefBytes, after an optional note line. Windows on screen come
// first; the ones that do not fit are counted in a final "+N more" line.
func brief(st control.State, note string) string {
	var b strings.Builder
	b.Grow(1024)
	b.WriteString("Desktop state.\n")
	b.WriteString(note) // counts against the size limit below
	b.WriteString("Screens:\n")
	for _, o := range st.Outputs {
		line := outputLine(st, o)
		if b.Len()+len(line) > maxBriefBytes/2 {
			b.WriteString("- more screens not listed\n")
			break
		}
		b.WriteString(line)
	}
	if len(st.Windows) == 0 {
		b.WriteString("Windows: none\n")
		return b.String()
	}
	b.WriteString("Windows (id, app, screen, workspace, state):\n")
	// Room for the "+N more windows" line, whatever N becomes.
	reserve := len("+ more windows\n") + len(strconv.Itoa(len(st.Windows)))
	written := 0
	full := false
	for _, onScreen := range [2]bool{true, false} {
		for _, w := range st.Windows {
			if full || w.Visible != onScreen {
				continue
			}
			line := windowLine(st, w)
			if b.Len()+len(line)+reserve > maxBriefBytes {
				full = true
				continue
			}
			b.WriteString(line)
			written++
		}
	}
	if n := len(st.Windows) - written; n > 0 {
		b.WriteString("+")
		b.WriteString(strconv.Itoa(n))
		b.WriteString(" more windows\n")
	}
	return b.String()
}

func outputLine(st control.State, o control.Output) string {
	var b strings.Builder
	b.WriteString("- ")
	b.WriteString(cleanText(o.Name, 32))
	if o.Active > 0 {
		b.WriteString(": shows workspace ")
		b.WriteString(strconv.Itoa(o.Active))
	} else {
		b.WriteString(": shows a hidden workspace")
	}
	b.WriteString(" of ")
	b.WriteString(strconv.Itoa(o.Count))
	if o.Name == st.Output {
		b.WriteString(", focused")
	}
	b.WriteString("\n")
	return b.String()
}

func windowLine(st control.State, w control.Window) string {
	var b strings.Builder
	b.WriteString("- ")
	b.WriteString(strconv.FormatUint(w.ID, 10))
	b.WriteString(" ")
	b.WriteString(strconv.Quote(cleanText(w.AppID, maxAppIDRunes)))
	b.WriteString(", ")
	b.WriteString(cleanText(w.Output, 32))
	if w.Workspace > 0 {
		b.WriteString(", workspace ")
		b.WriteString(strconv.Itoa(w.Workspace))
	} else {
		b.WriteString(", hidden workspace")
	}
	if w.Visible {
		b.WriteString(", on screen")
	} else {
		b.WriteString(", not on screen")
	}
	if w.ID == st.FocusedID() {
		b.WriteString(", focused")
	}
	if w.Hidden {
		b.WriteString(", stashed")
	} else if w.Floating {
		b.WriteString(", floating")
	}
	if w.Fullscreen {
		b.WriteString(", fullscreen")
	}
	b.WriteString("\n")
	return b.String()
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

// windowRect returns the output and the output-local logical rect of window
// id: its floating rect, its tile, or the whole output when it covers its
// workspace. The rect is not clipped. visible reports that the window is on
// screen and its rect intersects its output. An unknown window gives "".
func windowRect(st control.State, id uint64) (output string, r domain.Rect, visible bool) {
	w, ok := findWindow(st, id)
	if !ok {
		return "", domain.Rect{}, false
	}
	o, ok := findOutput(st, w.Output)
	if !ok {
		return w.Output, domain.Rect{}, false
	}
	ws, wsOK := findWorkspace(st, w.WorkspaceID)
	shown := w.Visible && !w.Hidden && (!wsOK || ws.Visible)
	switch {
	case wsOK && ws.Cover == id:
		r = domain.Rect{W: o.Width, H: o.Height}
	case w.Rect != nil:
		r = toRect(w.Rect.X, w.Rect.Y, w.Rect.Width, w.Rect.Height)
	default:
		tile, col, found := findTile(ws, wsOK, id)
		if !found {
			return w.Output, domain.Rect{}, false
		}
		r = toRect(tile.X, tile.Y, tile.Width, tile.Height)
		if col.Tabbed && ws.Columns[col.index].Windows[col.Active-1].ID != id {
			shown = false // a background tab
		}
		if ws.Cover != 0 {
			shown = false // under the workspace's fullscreen window
		}
	}
	visible = shown && r.W > 0 && r.H > 0 &&
		r.X < o.Width && r.Y < o.Height && r.X+r.W > 0 && r.Y+r.H > 0
	return w.Output, r, visible
}

// outputScale returns the scale of the named output, 1 when unknown.
func outputScale(st control.State, name string) float64 {
	if o, ok := findOutput(st, name); ok && o.Scale > 0 {
		return o.Scale
	}
	return 1
}

// currentWorkspace returns the focused output and the number of the
// workspace it shows; ok is false when it shows a hidden workspace or no
// output is focused.
func currentWorkspace(st control.State) (output string, number int, ok bool) {
	o, found := findOutput(st, st.Output)
	if !found || o.Active < 1 {
		return st.Output, 0, false
	}
	return o.Name, o.Active, true
}

func findWindow(st control.State, id uint64) (control.Window, bool) {
	for _, w := range st.Windows {
		if w.ID == id {
			return w, true
		}
	}
	return control.Window{}, false
}

func findOutput(st control.State, name string) (control.Output, bool) {
	for _, o := range st.Outputs {
		if o.Name == name && name != "" {
			return o, true
		}
	}
	return control.Output{}, false
}

func findWorkspace(st control.State, id string) (control.Workspace, bool) {
	for _, ws := range st.Workspaces {
		if ws.ID == id && id != "" {
			return ws, true
		}
	}
	return control.Workspace{}, false
}

type columnRef struct {
	index  int
	Tabbed bool
	Active int
}

func findTile(ws control.Workspace, ok bool, id uint64) (control.Tile, columnRef, bool) {
	if !ok {
		return control.Tile{}, columnRef{}, false
	}
	for ci, c := range ws.Columns {
		for _, t := range c.Windows {
			if t.ID == id {
				tabbed := c.Tabbed && c.Active >= 1 && c.Active <= len(c.Windows)
				return t, columnRef{index: ci, Tabbed: tabbed, Active: c.Active}, true
			}
		}
	}
	return control.Tile{}, columnRef{}, false
}

// toRect rounds the edges of a logical rectangle to whole pixels.
func toRect(x, y, w, h float64) domain.Rect {
	x0, y0 := math.Round(x), math.Round(y)
	x1, y1 := math.Round(x+w), math.Round(y+h)
	return domain.Rect{X: int(x0), Y: int(y0), W: int(x1 - x0), H: int(y1 - y0)}
}
