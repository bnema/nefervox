package desktop

import (
	"encoding/json"
	"fmt"
	"os"
	"strings"
	"testing"

	"bnema.dev/libnefer/control"
	"github.com/stretchr/testify/require"

	"bnema.dev/nefervox/internal/domain"
)

// loadState decodes testdata/state.json: DP-1 (scale 1.25, focused) shows
// workspace 1 (scroll: a tile, a tabbed column, a tile scrolled off screen,
// a float, a stashed window) and hides workspace 2; HDMI-A-1 shows workspace
// 3 (cascade) covered by a fullscreen window.
func loadState(t *testing.T) control.State {
	t.Helper()
	b, err := os.ReadFile("testdata/state.json")
	require.NoError(t, err)
	var st control.State
	require.NoError(t, json.Unmarshal(b, &st))
	return st
}

func TestBrief(t *testing.T) {
	require.Equal(t, `Desktop state.
Screens:
- DP-1: shows workspace 1 of 2, focused
- HDMI-A-1: shows workspace 3 of 1
Windows (id, app, screen, workspace, state):
- 10 "firefox", DP-1, workspace 1, on screen, focused
- 11 "foot", DP-1, workspace 1, on screen
- 13 "org.gnome.Nautilus", DP-1, workspace 1, on screen
- 14 "pavucontrol", DP-1, workspace 1, on screen, floating
- 20 "mpv", HDMI-A-1, workspace 3, on screen, fullscreen
- 21 "thunderbird", HDMI-A-1, workspace 3, on screen
- 12 "foot", DP-1, workspace 1, not on screen
- 15 "keepassxc", DP-1, workspace 1, not on screen, stashed
- 22 "signal", DP-1, workspace 2, not on screen
`, brief(loadState(t), ""))
}

func TestBriefEmpty(t *testing.T) {
	require.Equal(t, "Desktop state.\nScreens:\nWindows: none\n", brief(control.State{}, ""))
}

func TestBriefTruncates(t *testing.T) {
	st := loadState(t)
	long := strings.Repeat("x", 200)
	st.Windows = st.Windows[:0]
	for i := range 300 {
		st.Windows = append(st.Windows, control.Window{
			ID: uint64(i + 1), AppID: long, Output: "DP-1", Workspace: 1, Visible: i%2 == 0,
		})
	}
	got := brief(st, "")
	require.LessOrEqual(t, len(got), maxBriefBytes)
	lines := strings.Split(strings.TrimSuffix(got, "\n"), "\n")
	listed := 0
	for _, l := range lines {
		if strings.HasPrefix(l, "- ") && strings.Contains(l, `"x`) {
			listed++
			require.Contains(t, l, ", on screen", "on-screen windows come first")
			require.Contains(t, l, "x…\"", "app ids are capped")
		}
	}
	require.Greater(t, listed, 0)
	require.Equal(t, fmt.Sprintf("+%d more windows", 300-listed), lines[len(lines)-1])
}

func TestWindowRect(t *testing.T) {
	st := loadState(t)
	for _, tc := range []struct {
		name    string
		id      uint64
		output  string
		rect    domain.Rect
		visible bool
	}{
		{"scroll tile", 10, "DP-1", domain.Rect{X: 0, Y: 0, W: 1024, H: 1152}, true},
		{"active tab", 11, "DP-1", domain.Rect{X: 1024, Y: 24, W: 1024, H: 1128}, true},
		{"background tab", 12, "DP-1", domain.Rect{X: 1024, Y: 24, W: 1024, H: 1128}, false},
		{"scrolled off screen", 13, "DP-1", domain.Rect{X: 2048, Y: 0, W: 1024, H: 1152}, false},
		{"float rounded", 14, "DP-1", domain.Rect{X: 600, Y: 301, W: 640, H: 480}, true},
		{"stash hidden", 15, "DP-1", domain.Rect{}, false},
		{"fullscreen cover", 20, "HDMI-A-1", domain.Rect{X: 0, Y: 0, W: 1920, H: 1080}, true},
		{"under the cover", 21, "HDMI-A-1", domain.Rect{X: 0, Y: 0, W: 960, H: 1080}, false},
		{"hidden workspace", 22, "DP-1", domain.Rect{X: 0, Y: 0, W: 2048, H: 1152}, false},
		{"unknown", 99, "", domain.Rect{}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			output, r, visible := windowRect(st, tc.id)
			require.Equal(t, tc.output, output)
			require.Equal(t, tc.rect, r)
			require.Equal(t, tc.visible, visible)
		})
	}
}

// Cases the fixture does not hold, built from it.
func TestWindowRectEdgeCases(t *testing.T) {
	t.Run("float over a fullscreen cover", func(t *testing.T) {
		// A float has its own rect; whether the cover hides it is the
		// server's visible flag, not the cover.
		for _, shown := range []bool{true, false} {
			st := loadState(t)
			st.Workspaces[0].Cover = 10
			st.Windows[4].Visible = shown // window 14, floating on a-1
			output, r, visible := windowRect(st, 14)
			require.Equal(t, "DP-1", output)
			require.Equal(t, domain.Rect{X: 600, Y: 301, W: 640, H: 480}, r)
			require.Equal(t, shown, visible)
		}
	})
	t.Run("window in a visible stash", func(t *testing.T) {
		// A shown stash makes its windows visible and not hidden, but the
		// state gives a stashed window no rect and no tile, so it cannot be
		// highlighted.
		st := loadState(t)
		st.Windows[5].Visible, st.Windows[5].Hidden = true, false // window 15
		output, r, visible := windowRect(st, 15)
		require.Equal(t, "DP-1", output)
		require.Equal(t, domain.Rect{}, r)
		require.False(t, visible)
	})
}

func TestCurrentWorkspace(t *testing.T) {
	st := loadState(t)
	output, n, ok := currentWorkspace(st)
	require.True(t, ok)
	require.Equal(t, "DP-1", output)
	require.Equal(t, 1, n)

	st.Output = "HDMI-A-1"
	output, n, ok = currentWorkspace(st)
	require.True(t, ok)
	require.Equal(t, "HDMI-A-1", output)
	require.Equal(t, 3, n)

	st.Outputs[1].Active = 0 // a hidden workspace is shown
	_, _, ok = currentWorkspace(st)
	require.False(t, ok)

	st.Output = ""
	_, _, ok = currentWorkspace(st)
	require.False(t, ok)
}

func TestOutputScale(t *testing.T) {
	st := loadState(t)
	require.Equal(t, 1.25, outputScale(st, "DP-1"))
	require.Equal(t, 1.0, outputScale(st, "HDMI-A-1"))
	require.Equal(t, 1.0, outputScale(st, "gone"))
}
