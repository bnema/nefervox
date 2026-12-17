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
	writeMeta(t, srv, `{"id":"desktop","wayland":"wayland-1"}`)
	h := portsmocks.NewMockHighlighter(t)
	h.EXPECT().Clear().Return(nil).Once()
	e := Executors{Opts: Options{RuntimeDir: srv.RuntimeDir(), Display: "wayland-1", Highlighter: h}}

	x, err := e.Open(context.Background(), false)
	require.NoError(t, err)
	b, err := os.ReadFile(filepath.Join("testdata", "state.json"))
	require.NoError(t, err)
	var st control.State
	require.NoError(t, st.UnmarshalJSON(b))
	require.Equal(t, brief(st, ""), x.Brief())
	require.NotEmpty(t, x.Brief())
	require.Equal(t, []string{control.OpHello, control.OpSubscribe}, ops(srv))
	require.NotNil(t, x.Lost())
	require.NoError(t, x.LossErr())

	require.NoError(t, x.Close())
	require.NoError(t, x.Close(), "Close is idempotent and clears once")
}

// Keep leaves the highlight for the linger instead of clearing it; the
// removal is scheduled once.
func TestKeepLeavesHighlight(t *testing.T) {
	for _, tc := range []struct {
		name   string
		linger time.Duration
		want   time.Duration
	}{
		{"default linger", 0, defaultLinger},
		{"configured linger", 3 * time.Second, 3 * time.Second},
	} {
		t.Run(tc.name, func(t *testing.T) {
			srv := newServer(t, fullCaps, []string{"input"}, "open.jsonl")
			h := portsmocks.NewMockHighlighter(t)
			h.EXPECT().ClearAfter(tc.want).Return().Once() // no Clear
			x, err := Executors{Opts: Options{RuntimeDir: srv.RuntimeDir(), Highlighter: h, Linger: tc.linger}}.Open(context.Background(), false)
			require.NoError(t, err)
			path, err := x.Keep(context.Background())
			require.NoError(t, err)
			require.Empty(t, path)
			require.NoError(t, x.Close())
			require.NoError(t, x.Close(), "the linger is scheduled once")
		})
	}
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
		{"libwayland default matches", `{"id":"desktop","wayland":"wayland-0"}`, "", "", true},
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

// On another display, or when the session's display is unknown (no
// meta.json), look is withheld (no vision), the brief says that highlight is
// unavailable, and highlight fails as a tool error before any drawing; the
// command goes on. On the session's display both work.
func TestOpenWithoutConfirmedDisplay(t *testing.T) {
	const note = "highlight is unavailable: nefervox cannot confirm it runs on this session's Wayland display\n"
	for _, tc := range []struct {
		name    string
		meta    string
		display string
		same    bool
	}{
		{"same display", `{"id":"desktop","wayland":"wayland-1"}`, "wayland-1", true},
		{"other display", `{"id":"desktop","wayland":"wayland-1"}`, "wayland-2", false},
		{"no meta", "", "wayland-1", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			srv := newServer(t, fullCaps, []string{"input"}, "open.jsonl")
			if tc.meta != "" {
				writeMeta(t, srv, tc.meta)
			}
			h := portsmocks.NewMockHighlighter(t) // no Show unless on the session's display
			h.EXPECT().Clear().Return(nil).Once()
			capturer := desktopmocks.NewMockCapturer(t) // never captures here
			e := Executors{Opts: Options{RuntimeDir: srv.RuntimeDir(), Display: tc.display, Highlighter: h, Capture: capturer}}
			x, err := e.Open(context.Background(), true)
			require.NoError(t, err)
			st := loadState(t)
			require.Equal(t, tc.same, x.Vision())
			if tc.same {
				require.Equal(t, brief(st, ""), x.Brief())
				require.NotContains(t, x.Brief(), "unavailable")
			} else {
				require.Equal(t, brief(st, note), x.Brief())
				require.True(t, strings.HasPrefix(x.Brief(), "Desktop state.\n"+note))
				_, err = x.Run(context.Background(), domain.Action{Tool: domain.ToolHighlight, Window: st.Windows[0].ID})
				require.ErrorIs(t, err, domain.ErrActionFailed)
				require.ErrorContains(t, err, "Wayland display")
			}
			require.NoError(t, x.Close())
		})
	}
}

// Without vision or a capturer there is no look, whatever the display.
func TestOpenWithoutVision(t *testing.T) {
	for name, tc := range map[string]struct {
		vision  bool
		capture bool
	}{
		"no vision":   {false, true},
		"no capturer": {true, false},
	} {
		t.Run(name, func(t *testing.T) {
			srv := newServer(t, fullCaps, []string{"input"}, "open.jsonl")
			writeMeta(t, srv, `{"id":"desktop","wayland":"wayland-1"}`)
			opts := Options{RuntimeDir: srv.RuntimeDir(), Display: "wayland-1"}
			if tc.capture {
				opts.Capture = desktopmocks.NewMockCapturer(t)
			}
			x, err := Executors{Opts: opts}.Open(context.Background(), tc.vision)
			require.NoError(t, err)
			require.False(t, x.Vision())
			require.NoError(t, x.Close())
		})
	}
}
