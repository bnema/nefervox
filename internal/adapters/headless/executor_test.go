package headless

import (
	"testing"

	"bnema.dev/libnefer/control"
	"github.com/stretchr/testify/require"

	"bnema.dev/nefervox/internal/domain"
)

func TestExecutorRun(t *testing.T) {
	const focused = "ok: editor focused, 1 window(s)"
	png := []byte("inline screenshot")
	for _, tc := range []struct {
		action  domain.Action
		want    domain.ToolResult
		request control.Request
	}{
		{domain.Action{Tool: domain.ToolTypeText, Text: "note"}, domain.ToolResult{Text: focused}, control.Request{Op: control.OpInject, Kind: control.KindType, Text: "note"}},
		{domain.Action{Tool: domain.ToolPressKey, Key: "Return"}, domain.ToolResult{Text: focused}, control.Request{Op: control.OpInject, Kind: control.KindKey, Combo: "Return"}},
		{domain.Action{Tool: domain.ToolReadDocument}, domain.ToolResult{Text: "note\n"}, control.Request{Op: control.OpInject, Kind: control.KindKey, Combo: "F2"}},
		{domain.Action{Tool: domain.ToolLook}, domain.ToolResult{Text: "screenshot attached", Image: png, ImageRole: domain.ImageLook}, control.Request{Op: control.OpShot, Inline: true}},
	} {
		t.Run(string(tc.action.Tool), func(t *testing.T) {
			w, srv := testWorkspace(t)
			e := executor{ws: w}
			win := control.Window{ID: 1, Marks: []string{editorMark}}
			srv.Handle(control.OpInject, func(control.Request) control.Reply {
				return control.Reply{OK: true, Done: control.Presented, State: control.State{Window: &win, Windows: []control.Window{win}}}
			})
			if tc.action.Tool == domain.ToolReadDocument {
				scriptSave(srv, w, "note\n")
			}
			srv.Handle(control.OpShot, func(control.Request) control.Reply {
				return control.Reply{OK: true, Done: control.Presented, Shots: []control.Shot{{PNG: png}}}
			})
			got, err := e.Run(t.Context(), tc.action)
			require.NoError(t, err)
			require.Equal(t, tc.want, got)
			reqs := srv.Requests()
			require.Len(t, reqs, 2) // hello and one tool request
			r := reqs[1]
			require.Equal(t, tc.request, control.Request{Op: r.Op, Kind: r.Kind, Text: r.Text, Combo: r.Combo, Inline: r.Inline})
		})
	}
}

func TestExecutorRunLostFocus(t *testing.T) {
	w, srv := testWorkspace(t)
	e := executor{ws: w}
	srv.Handle(control.OpInject, func(control.Request) control.Reply {
		return control.Reply{OK: true, Done: control.Presented, State: control.State{Window: &control.Window{ID: 2}}}
	})
	for _, a := range []domain.Action{
		{Tool: domain.ToolTypeText, Text: "note"},
		{Tool: domain.ToolPressKey, Key: "Return"},
		{Tool: domain.ToolReadDocument},
	} {
		got, err := e.Run(t.Context(), a)
		require.ErrorIs(t, err, domain.ErrUnexpectedState)
		require.Empty(t, got)
	}
}

func TestExecutorRejectsUnsupportedTool(t *testing.T) {
	e := executor{}
	got, err := e.Run(t.Context(), domain.Action{Tool: domain.ToolCloseWindow})
	require.ErrorIs(t, err, domain.ErrActionFailed)
	require.ErrorContains(t, err, "unsupported editor tool")
	require.Empty(t, got)
	require.Nil(t, e.Lost())
	require.NoError(t, e.LossErr())
}
