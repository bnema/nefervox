package desktop

import (
	"fmt"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestWindowState(t *testing.T) {
	for _, tt := range []struct {
		name               string
		raw                []byte
		active, fullscreen bool
	}{
		{"empty clears flags", nil, false, false},
		{"activated", []byte{2, 0, 0, 0}, true, false},
		{"fullscreen", []byte{3, 0, 0, 0}, false, true},
		{"both with unknown and partial", []byte{99, 0, 0, 0, 3, 0, 0, 0, 2, 0, 0, 0, 1}, true, true},
		{"wrong endian and partial", []byte{0, 0, 0, 2, 3, 0}, false, false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			p := pendingWindow{winInfo: winInfo{Activated: true, Fullscreen: true}}
			p.state(tt.raw)
			require.Equal(t, tt.active, p.Activated)
			require.Equal(t, tt.fullscreen, p.Fullscreen)
		})
	}
}

func TestWindowBatches(t *testing.T) {
	for _, tt := range []struct {
		name             string
		closedBeforeDone bool
	}{
		{"published", false}, {"closed before first done", true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			b := newModelBuilder()
			first, second := b.announceWindow(), b.announceWindow()
			resolve := func(id uint32) string { return map[uint32]string{11: "HDMI-A-1", 22: "DP-1"}[id] }
			first.AppID, first.Title = "editor", "old"
			first.state([]byte{2, 0, 0, 0})
			first.output(11, true)
			first.output(99, true)
			first.output(22, true)
			require.Empty(t, b.current.Windows)
			b.windowDone(second.ID, resolve)
			if tt.closedBeforeDone {
				b.windowClosed(first.ID)
				b.windowDone(first.ID, resolve)
				require.Equal(t, []winInfo{{ID: 2}}, b.current.Windows)
			} else {
				b.windowDone(first.ID, resolve)
				want := winInfo{ID: 1, AppID: "editor", Title: "old", Activated: true, Outputs: []string{"HDMI-A-1", "DP-1"}}
				require.Equal(t, []winInfo{want, {ID: 2}}, b.current.Windows)
				first.Title = "new"
				first.output(22, false)
				first.state(nil)
				require.Equal(t, want, b.current.Windows[0])
				b.windowDone(first.ID, resolve)
				want.Title, want.Activated, want.Outputs = "new", false, []string{"HDMI-A-1"}
				require.Equal(t, want, b.current.Windows[0])
				b.windowClosed(first.ID)
				require.Equal(t, []winInfo{{ID: 2}}, b.current.Windows)
			}
			require.Equal(t, uint64(3), b.announceWindow().ID)
		})
	}
}

func TestWorkspaceBatches(t *testing.T) {
	for _, tt := range []struct {
		name   string
		number int
	}{
		{"1", 1}, {"99", 99}, {"007", 7}, {"coding", 1}, {"0", 1}, {"100", 1}, {"-1", 1}, {"", 1}, {"10", 1},
	} {
		t.Run(tt.name, func(t *testing.T) {
			b := newModelBuilder()
			g := b.announceGroup(3)
			first, second := b.announceWorkspace(4), b.announceWorkspace(5)
			first.Name, second.Name = "10", tt.name
			second.state(3)
			g.output(9, true)
			g.workspace(second.id, true) // numbering follows announce order, not enter order
			g.workspace(first.id, true)
			outputs := map[uint32]outInfo{9: {Name: "HDMI", LogicalW: 1920, LogicalH: 1080}, 8: {Name: "DP"}}
			b.updateOutputs(outputs)
			require.Empty(t, b.current.Outputs[1].Workspaces)
			b.workspaceDone()
			b.updateOutputs(outputs)
			want := wsInfo{Name: tt.name, Number: tt.number, Active: true}
			// The first "10" in announce order keeps its number.
			require.Equal(t, []outInfo{{Name: "DP"}, {Name: "HDMI", LogicalW: 1920, LogicalH: 1080, Workspaces: []wsInfo{{Name: "10", Number: 10}, want}}}, b.current.Outputs)
			got, ok := b.current.Workspace("HDMI", tt.number)
			require.True(t, ok)
			require.Equal(t, want, got)
			id, ok := b.workspaceTarget(outputs, "HDMI", tt.number)
			require.True(t, ok)
			require.Equal(t, second.id, id)
			b.removeWorkspace(second)
			b.updateOutputs(outputs)
			require.Len(t, b.current.Outputs[1].Workspaces, 2)
			b.workspaceDone()
			b.updateOutputs(outputs)
			require.Len(t, b.current.Outputs[1].Workspaces, 1)
		})
	}
}

func TestFocusedOutput(t *testing.T) {
	outputs := []outInfo{{Name: "DP-1"}, {Name: "HDMI-A-1"}}
	for _, tt := range []struct {
		name string
		m    model
		want string
	}{
		{"no outputs", model{}, ""},
		{"nothing focused", model{Outputs: outputs, Windows: []winInfo{{Outputs: []string{"HDMI-A-1"}}}}, "DP-1"},
		{"focused but no membership", model{Outputs: outputs, Windows: []winInfo{{Activated: true}}}, "DP-1"},
		{"last entered", model{Outputs: outputs, Windows: []winInfo{{Activated: true, Outputs: []string{"DP-1", "HDMI-A-1"}}}}, "HDMI-A-1"},
	} {
		t.Run(tt.name, func(t *testing.T) { require.Equal(t, tt.want, tt.m.FocusedOutput()) })
	}
}

func TestWorkspaceNumbers(t *testing.T) {
	for _, tt := range []struct {
		names []string
		want  []int
	}{
		{[]string{"2", "web"}, []int{2, 1}},
		{[]string{"1", "1"}, []int{1, 2}},
		{[]string{"web", "1", "mail", "3"}, []int{2, 1, 4, 3}},
		{[]string{"02", "2", "x"}, []int{2, 1, 3}},
	} {
		t.Run(fmt.Sprint(tt.names), func(t *testing.T) {
			entries := make([]workspaceEntry, len(tt.names))
			for i, name := range tt.names {
				entries[i].Name = name
			}
			numberWorkspaces(entries)
			var got []int
			for _, e := range entries {
				got = append(got, e.Number)
			}
			require.Equal(t, tt.want, got)
		})
	}
	t.Run("more than 99", func(t *testing.T) {
		entries := make([]workspaceEntry, 101)
		numberWorkspaces(entries)
		require.Equal(t, 99, entries[98].Number)
		require.Zero(t, entries[99].Number)
		require.Zero(t, entries[100].Number)
	})
}

// Hotplug: the window enters an output before the compositor describes it.
func TestWindowOutputDescribedLater(t *testing.T) {
	b := newModelBuilder()
	p := b.announceWindow()
	p.state([]byte{2, 0, 0, 0})
	p.output(7, true)               // output_enter
	outputs := map[uint32]outInfo{} // wl_output not yet done
	b.windowDone(p.ID, func(id uint32) string { return outputs[id].Name })
	b.updateOutputs(outputs)
	require.Empty(t, b.current.Windows[0].Outputs)
	require.Empty(t, b.current.FocusedOutput())
	outputs[7] = outInfo{Name: "HDMI-A-1"} // wl_output.done
	b.updateOutputs(outputs)
	require.Equal(t, []string{"HDMI-A-1"}, b.current.Windows[0].Outputs)
	require.Equal(t, "HDMI-A-1", b.current.FocusedOutput())
	delete(outputs, 7) // unplugged before output_leave
	b.updateOutputs(outputs)
	require.Empty(t, b.current.Windows[0].Outputs)
	b.windowClosed(p.ID)
	require.Empty(t, b.windowOutputs)
}
