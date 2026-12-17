package desktop

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"bnema.dev/libnefer/control"
	"bnema.dev/libnefer/control/controltest"
	"github.com/stretchr/testify/require"

	"bnema.dev/nefervox/internal/domain"
	desktopmocks "bnema.dev/nefervox/internal/mocks/desktop"
	portsmocks "bnema.dev/nefervox/internal/mocks/ports"
)

var fullCaps = []string{"read", "act", "input", "capture"}

// newServer serves a desktop session whose hello advertises caps and events.
func newServer(t *testing.T, caps, events []string, streams ...string) *controltest.Server {
	t.Helper()
	srv := controltest.NewServer(t, "desktop")
	srv.Handle(control.OpHello, func(control.Request) control.Reply {
		return control.Reply{OK: true, V: 1, Caps: caps, Events: events}
	})
	for _, s := range streams {
		srv.ReplayStream(filepath.Join("testdata", "stream", s))
	}
	return srv
}

func executors(srv *controltest.Server) Executors {
	return Executors{Opts: Options{RuntimeDir: srv.RuntimeDir()}}
}

func ops(srv *controltest.Server) []string {
	var out []string
	for _, r := range srv.Requests() {
		out = append(out, r.Op)
	}
	return out
}

func TestTools(t *testing.T) {
	require.Equal(t, "desktop", Executors{}.Tools().Name)
}

func TestCheck(t *testing.T) {
	srv := newServer(t, fullCaps, []string{"input"})
	require.NoError(t, executors(srv).Check())
	require.Empty(t, srv.Requests(), "Check does not connect")

	err := Executors{Opts: Options{RuntimeDir: t.TempDir()}}.Check()
	require.ErrorIs(t, err, domain.ErrDesktopUnavailable)
	require.ErrorContains(t, err, "control.desktop = on")

	err = Executors{Opts: Options{SessionID: "Bad", RuntimeDir: t.TempDir()}}.Check()
	require.ErrorIs(t, err, domain.ErrDesktopUnavailable)
}

func TestOpenNoSocket(t *testing.T) {
	_, err := Executors{Opts: Options{RuntimeDir: t.TempDir()}}.Open(context.Background(), false)
	require.ErrorIs(t, err, domain.ErrDesktopUnavailable)
	require.ErrorContains(t, err, "control.desktop = on")
}

func TestOpenRefusesMissingCaps(t *testing.T) {
	for _, caps := range [][]string{{}, {"read"}, {"act", "input"}} {
		srv := newServer(t, caps, []string{"state", "locked", "end", "input"}, "open.jsonl")
		_, err := executors(srv).Open(context.Background(), false)
		require.ErrorIs(t, err, domain.ErrDesktopUnavailable, "caps %v", caps)
		require.ErrorContains(t, err, "/etc/neferwl/control-allow")
		require.Equal(t, []string{control.OpHello}, ops(srv), "no subscribe without rights")
	}
}

func TestOpenRequiresInputEvents(t *testing.T) {
	for name, events := range map[string][]string{
		"no events":  nil,
		"no input":   {"state", "locked", "end"},
		"empty list": {},
	} {
		t.Run(name, func(t *testing.T) {
			srv := newServer(t, fullCaps, events, "open.jsonl")
			_, err := executors(srv).Open(context.Background(), false)
			require.ErrorIs(t, err, domain.ErrDesktopUnavailable)
			require.ErrorContains(t, err, "NeferWL v0.20.0 or later is required")
			require.Equal(t, []string{control.OpHello}, ops(srv), "no subscribe sent")
		})
	}
}

func TestOpenFirstEvent(t *testing.T) {
	srv := newServer(t, fullCaps, []string{"input"}, "locked.jsonl")
	_, err := executors(srv).Open(context.Background(), false)
	require.ErrorIs(t, err, domain.ErrDesktopLocked)

	srv = newServer(t, fullCaps, []string{"input"}, "dropped.jsonl")
	_, err = executors(srv).Open(context.Background(), false)
	require.ErrorIs(t, err, domain.ErrSessionLost)
}

func TestOpenCanceled(t *testing.T) {
	srv := newServer(t, fullCaps, []string{"input"}, "open.jsonl")
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_, err := executors(srv).Open(ctx, false)
	require.ErrorIs(t, err, context.Canceled)
}

func TestOpenAndClose(t *testing.T) {
	srv := newServer(t, fullCaps, []string{"state", "locked", "end", "input"}, "open.jsonl")
	h := portsmocks.NewMockHighlighter(t)
	h.EXPECT().Clear().Return(nil).Once()
	e := Executors{Opts: Options{RuntimeDir: srv.RuntimeDir(), Highlighter: h}}

	x, err := e.Open(context.Background(), false)
	require.NoError(t, err)
	b, err := os.ReadFile(filepath.Join("testdata", "state.json"))
	require.NoError(t, err)
	var st control.State
	require.NoError(t, st.UnmarshalJSON(b))
	require.Equal(t, brief(st), x.Brief())
	require.NotEmpty(t, x.Brief())
	require.Equal(t, []string{control.OpHello, control.OpSubscribe}, ops(srv))
	require.NotNil(t, x.Lost())
	require.NoError(t, x.LossErr())

	require.NoError(t, x.Close())
	require.NoError(t, x.Close(), "Close is idempotent and clears once")
}

func TestKeepLeavesHighlight(t *testing.T) {
	srv := newServer(t, fullCaps, []string{"input"}, "open.jsonl")
	h := portsmocks.NewMockHighlighter(t)
	h.EXPECT().ClearAfter(defaultLinger).Return().Once() // no Clear
	x, err := Executors{Opts: Options{RuntimeDir: srv.RuntimeDir(), Highlighter: h}}.Open(context.Background(), true)
	require.NoError(t, err)
	path, err := x.Keep(context.Background())
	require.NoError(t, err)
	require.Empty(t, path)
	require.NoError(t, x.Close())
}

func TestKeepUsesConfiguredLinger(t *testing.T) {
	srv := newServer(t, fullCaps, []string{"input"}, "open.jsonl")
	h := portsmocks.NewMockHighlighter(t)
	h.EXPECT().ClearAfter(3 * time.Second).Return().Once()
	x, err := Executors{Opts: Options{RuntimeDir: srv.RuntimeDir(), Highlighter: h, Linger: 3 * time.Second}}.Open(context.Background(), false)
	require.NoError(t, err)
	_, err = x.Keep(context.Background())
	require.NoError(t, err)
	require.NoError(t, x.Close())
	require.NoError(t, x.Close(), "the linger is scheduled once")
}

// writeMeta records the session's Wayland socket name the way NeferWL does.
func writeMeta(t *testing.T, srv *controltest.Server, content string) {
	t.Helper()
	require.NoError(t, os.WriteFile(filepath.Join(filepath.Dir(srv.SocketPath()), "meta.json"), []byte(content), 0o600))
}

func TestCheckDisplay(t *testing.T) {
	const meta = `{"id":"desktop","wayland":"wayland-1"}`
	for _, tc := range []struct {
		name, meta, display, env string
		ok                       bool
	}{
		{"same name", meta, "wayland-1", "", true},
		{"same absolute path", meta, "{dir}/wayland-1", "", true},
		{"from WAYLAND_DISPLAY", meta, "", "wayland-1", true},
		{"other display", meta, "wayland-2", "", false},
		{"other environment", meta, "", "wayland-2", false},
		{"libwayland default", meta, "", "", false},
		{"no meta", "", "wayland-1", "", false},
		{"bad meta", `{"wayland":"../wayland-1"}`, "wayland-1", "", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("WAYLAND_DISPLAY", tc.env)
			srv := newServer(t, fullCaps, []string{"input"})
			if tc.meta != "" {
				writeMeta(t, srv, tc.meta)
			}
			display := strings.ReplaceAll(tc.display, "{dir}", srv.RuntimeDir())
			err := checkDisplay(srv.RuntimeDir(), "desktop", display)
			if tc.ok {
				require.NoError(t, err)
				return
			}
			require.ErrorIs(t, err, domain.ErrActionFailed)
			require.ErrorContains(t, err, `nefervox must run on the Wayland display of session "desktop"`)
		})
	}
}

// On another display, highlight and look fail as tool errors before any
// drawing or capture; the command goes on.
func TestOpenRefusesHighlightAndLookOnAnotherDisplay(t *testing.T) {
	srv := newServer(t, fullCaps, []string{"input"}, "open.jsonl")
	writeMeta(t, srv, `{"id":"desktop","wayland":"wayland-1"}`)
	h := portsmocks.NewMockHighlighter(t) // no Show
	h.EXPECT().Clear().Return(nil).Once()
	capturer := desktopmocks.NewMockCapturer(t) // no capture
	e := Executors{Opts: Options{RuntimeDir: srv.RuntimeDir(), Display: "wayland-2", Highlighter: h, Capture: capturer}}
	x, err := e.Open(context.Background(), true)
	require.NoError(t, err)
	st := loadState(t)
	id := st.Windows[0].ID
	for _, tool := range []domain.ToolName{domain.ToolHighlight, domain.ToolLook} {
		_, err = x.Run(context.Background(), domain.Action{Tool: tool, Window: id})
		require.ErrorIs(t, err, domain.ErrActionFailed, "%s", tool)
		require.ErrorContains(t, err, "Wayland display")
	}
	require.NoError(t, x.Close())
}
