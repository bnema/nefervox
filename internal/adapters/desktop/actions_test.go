package desktop

import (
	"bytes"
	"context"
	"strings"
	"sync/atomic"
	"testing"

	"bnema.dev/libnefer/control"
	"bnema.dev/libnefer/control/controltest"
	"bnema.dev/libnefer/control/unixsock"
	"bnema.dev/neferclient/capture"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"

	"bnema.dev/zerowrap"

	"bnema.dev/nefervox/internal/domain"
	desktopmocks "bnema.dev/nefervox/internal/mocks/desktop"
	portsmocks "bnema.dev/nefervox/internal/mocks/ports"
)

// fixtureRev is the revision of the first state in the action tests.
const fixtureRev = 7

type actionFixture struct {
	x    *executor
	srv  *controltest.Server
	feed feed
	st   control.State
	h    *portsmocks.MockHighlighter
}

// newActionFixture builds an executor whose control client talks to a
// controltest server and whose guard reads a mocked stream that starts with
// testdata/state.json at fixtureRev. Every do request is answered ok with
// that state unless the test replaces the handler. edits change the state
// first.
func newActionFixture(t *testing.T, edits ...func(*control.State)) *actionFixture {
	t.Helper()
	f := &actionFixture{st: loadState(t), h: portsmocks.NewMockHighlighter(t)}
	for _, edit := range edits {
		edit(&f.st)
	}
	f.srv = newServer(t, fullCaps, []string{"input"})
	f.reply(control.Reply{OK: true, Done: control.Settled, Rev: fixtureRev, State: f.st})
	c, err := unixsock.Dial(context.Background(), "desktop", control.WithRuntimeDir(f.srv.RuntimeDir()))
	require.NoError(t, err)

	f.feed = newFeed()
	f.x = &executor{
		client: c, highlighter: f.h, brief: brief(f.st, ""),
		guard: startGuard(streamFrom(t, f.feed), control.Event{Kind: control.EventReset, Rev: fixtureRev, State: f.st}),
	}
	t.Cleanup(func() {
		f.h.EXPECT().Clear().Return(nil).Maybe()
		require.NoError(t, f.x.Close())
		for _, r := range f.srv.Requests() {
			require.Contains(t, []string{control.OpHello, control.OpDo}, r.Op, "the desktop executor sends do requests only, never input")
		}
	})
	return f
}

func (f *actionFixture) reply(rep control.Reply) {
	f.srv.Handle(control.OpDo, func(control.Request) control.Reply { return rep })
}

func (f *actionFixture) fail(code string) {
	f.reply(control.Reply{ErrorCode: code})
}

// state delivers a state line and waits until the guard has handled it.
func (f *actionFixture) state(t *testing.T, rev, focus uint64) error {
	t.Helper()
	ev := stateEvent(control.EventState, rev, focus)
	ev.State.Windows = f.st.Windows
	f.feed.events <- ev
	return f.x.guard.waitRev(t.Context(), rev)
}

type sent struct{ action, target string }

func (f *actionFixture) dos() []sent {
	var out []sent
	for _, r := range f.srv.Requests() {
		if r.Op == control.OpDo {
			out = append(out, sent{r.Action, r.Target})
		}
	}
	return out
}

func TestRunSendsTargetedActions(t *testing.T) {
	for _, tc := range []struct {
		name   string
		action domain.Action
		want   []sent
	}{
		{"move to a workspace", domain.Action{Tool: domain.ToolMoveWindow, Window: 10, Workspace: 2},
			[]sent{{"move-window-to-workspace 2", "id:10"}}},
		{"move here", domain.Action{Tool: domain.ToolMoveWindow, Window: 22, Workspace: -1},
			[]sent{{"move-window-to-workspace 1", "id:22"}}},
		{"focus a window", domain.Action{Tool: domain.ToolFocusWindow, Window: 11},
			[]sent{{"mark nvx-focus", "id:11"}, {"focus-mark nvx-focus; unmark nvx-focus", ""}}},
		{"fullscreen", domain.Action{Tool: domain.ToolToggleFullscreen, Window: 13},
			[]sent{{"toggle-fullscreen", "id:13"}}},
		{"floating", domain.Action{Tool: domain.ToolToggleFloating, Window: 14},
			[]sent{{"toggle-floating", "id:14"}}},
		{"close", domain.Action{Tool: domain.ToolCloseWindow, Window: 21},
			[]sent{{"close-window", "id:21"}}},
		{"focus a workspace", domain.Action{Tool: domain.ToolFocusWorkspace, Workspace: 2},
			[]sent{{"focus-workspace 2", ""}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newActionFixture(t)
			res, err := f.x.Run(t.Context(), tc.action)
			require.NoError(t, err)
			require.True(t, strings.HasPrefix(res.Text, "ok: "), res.Text)
			require.Equal(t, tc.want, f.dos())
			for _, r := range f.srv.Requests() {
				if r.Op == control.OpDo {
					require.Equal(t, control.Settled, r.Wait)
					require.Equal(t, "5s", r.Timeout)
				}
			}
		})
	}
}

// lateCancel reports Canceled once canceled is set, without closing Done, so
// a request sent after that point fails before it is written.
type lateCancel struct {
	context.Context
	canceled atomic.Bool
}

func (c *lateCancel) Err() error {
	if c.canceled.Load() {
		return context.Canceled
	}
	return c.Context.Err()
}

// A failed focus request must not leave the temporary mark on the window,
// even when the command was canceled meanwhile.
func TestFocusWindowDropsMarkOnFailure(t *testing.T) {
	for _, tc := range []struct {
		name     string
		code     string // reply to focus-mark; empty: cancel after mark
		markCode string // reply to mark
		want     error
	}{
		{"server error", "forbidden", "", domain.ErrActionFailed},
		{"server timeout", "timeout", "", domain.ErrActionUncertain},
		{"canceled", "", "", context.Canceled},
		{"mark timeout", "", "timeout", domain.ErrActionUncertain},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newActionFixture(t)
			ctx := &lateCancel{Context: t.Context()}
			ok := control.Reply{OK: true, Done: control.Settled, Rev: fixtureRev, State: f.st}
			f.srv.Handle(control.OpDo, func(r control.Request) control.Reply {
				switch {
				case strings.HasPrefix(r.Action, "focus-mark"):
					return control.Reply{ErrorCode: tc.code}
				case r.Action == "mark nvx-focus" && tc.markCode != "":
					return control.Reply{ErrorCode: tc.markCode}
				case r.Action == "mark nvx-focus" && tc.code == "":
					ctx.canceled.Store(true)
				}
				return ok
			})
			_, err := f.x.Run(ctx, domain.Action{Tool: domain.ToolFocusWindow, Window: 11})
			require.ErrorIs(t, err, tc.want)
			want := []sent{{"mark nvx-focus", "id:11"}}
			if tc.code != "" && tc.markCode == "" {
				want = append(want, sent{"focus-mark nvx-focus; unmark nvx-focus", ""})
			}
			require.Equal(t, append(want, sent{"unmark nvx-focus", ""}), f.dos())
			reqs := f.srv.Requests()
			require.Equal(t, "1s", reqs[len(reqs)-1].Timeout)
		})
	}
}

func TestRunDeltaText(t *testing.T) {
	f := newActionFixture(t)
	res, err := f.x.Run(t.Context(), domain.Action{Tool: domain.ToolToggleFloating, Window: 14})
	require.NoError(t, err)
	require.Equal(t, "ok: window 14 on DP-1 #1, on screen, floating; DP-1 shows #1, focused 10", res.Text)

	res, err = f.x.Run(t.Context(), domain.Action{Tool: domain.ToolFocusWorkspace, Workspace: -1})
	require.NoError(t, err)
	require.Equal(t, "ok: already shown; DP-1 shows #1, focused 10", res.Text)
	require.Len(t, f.dos(), 1, "the focused workspace is already shown: no request")
}

func TestRunRefusesWithoutRequest(t *testing.T) {
	for _, tc := range []struct {
		name   string
		action domain.Action
		want   error
		text   string
	}{
		{"unknown window", domain.Action{Tool: domain.ToolCloseWindow, Window: 99}, domain.ErrStaleTarget, ""},
		{"unknown focus target", domain.Action{Tool: domain.ToolFocusWindow, Window: 99}, domain.ErrStaleTarget, ""},
		{"here from another screen", domain.Action{Tool: domain.ToolMoveWindow, Window: 20, Workspace: -1}, domain.ErrActionFailed, "another screen"},
		{"editor tool", domain.Action{Tool: domain.ToolTypeText, Text: "x"}, domain.ErrActionFailed, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newActionFixture(t)
			_, err := f.x.Run(t.Context(), tc.action)
			require.ErrorIs(t, err, tc.want)
			require.ErrorContains(t, err, tc.text)
			require.Empty(t, f.dos())
		})
	}
}

func TestRunMapsServerErrors(t *testing.T) {
	for _, tc := range []struct {
		code string
		want error
	}{
		{"no-target", domain.ErrStaleTarget},
		{"locked", domain.ErrDesktopLocked},
		{"timeout", domain.ErrActionUncertain},
		{"forbidden", domain.ErrActionFailed},
		{"bad-request", domain.ErrActionFailed},
	} {
		t.Run(tc.code, func(t *testing.T) {
			f := newActionFixture(t)
			f.fail(tc.code)
			_, err := f.x.Run(t.Context(), domain.Action{Tool: domain.ToolCloseWindow, Window: 10})
			require.ErrorIs(t, err, tc.want)
		})
	}
}

func TestRunLosesSessionOnProtocolError(t *testing.T) {
	f := newActionFixture(t)
	f.srv.SetBehavior(control.OpDo, controltest.Behavior{Garbage: true})
	_, err := f.x.Run(t.Context(), domain.Action{Tool: domain.ToolCloseWindow, Window: 10})
	require.ErrorIs(t, err, domain.ErrSessionLost)
}

func TestRunCanceled(t *testing.T) {
	f := newActionFixture(t)
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	_, err := f.x.Run(ctx, domain.Action{Tool: domain.ToolCloseWindow, Window: 10})
	require.ErrorIs(t, err, context.Canceled)
	require.NotErrorIs(t, err, domain.ErrSessionLost)
}

func TestRunStopsAfterGuardTrip(t *testing.T) {
	f := newActionFixture(t)
	require.ErrorIs(t, f.state(t, fixtureRev+1, 11), domain.ErrFocusChanged)
	_, err := f.x.Run(t.Context(), domain.Action{Tool: domain.ToolCloseWindow, Window: 10})
	require.ErrorIs(t, err, domain.ErrFocusChanged)
	_, err = f.x.Run(t.Context(), domain.Action{Tool: domain.ToolHighlight, Window: 10})
	require.ErrorIs(t, err, domain.ErrFocusChanged)
	require.Empty(t, f.dos())
}

// Every gesture settles the guard, even when it fails, so focus checks go on.
func TestFailedActionKeepsFocusChecks(t *testing.T) {
	for name, prepare := range map[string]func(*actionFixture){
		"server refusal": func(f *actionFixture) { f.fail("forbidden") },
		"server timeout": func(f *actionFixture) { f.fail("timeout") },
		"stale target":   func(*actionFixture) {},
	} {
		t.Run(name, func(t *testing.T) {
			f := newActionFixture(t)
			prepare(f)
			id := uint64(10)
			if name == "stale target" {
				id = 99
			}
			_, err := f.x.Run(t.Context(), domain.Action{Tool: domain.ToolToggleFloating, Window: id})
			require.Error(t, err)
			require.ErrorIs(t, f.state(t, fixtureRev+1, 11), domain.ErrFocusChanged)
		})
	}
}

func TestRunWaitsForTheReplyState(t *testing.T) {
	f := newActionFixture(t)
	reply := f.st
	reply.Raw = nil // the reply carries the changed focus, not the fixture bytes
	reply.Window = &control.Window{ID: 11}
	sentDo := make(chan struct{}, 2)
	f.srv.Handle(control.OpDo, func(control.Request) control.Reply {
		sentDo <- struct{}{}
		return control.Reply{OK: true, Rev: fixtureRev + 1, State: reply}
	})
	done := make(chan error, 1)
	go func() {
		_, err := f.x.Run(t.Context(), domain.Action{Tool: domain.ToolFocusWindow, Window: 11})
		done <- err
	}()
	// Our own focus change arrives on the stream after our request: it is
	// accepted.
	<-sentDo
	require.NoError(t, f.state(t, fixtureRev+1, 11))
	require.NoError(t, <-done)
	// Later, focus moves elsewhere without us.
	require.ErrorIs(t, f.state(t, fixtureRev+2, 10), domain.ErrFocusChanged)
}

func TestPrompt(t *testing.T) {
	f := newActionFixture(t)
	require.Equal(t, "Close firefox?", f.x.Prompt(domain.Action{Tool: domain.ToolCloseWindow, Window: 10}))
	require.Equal(t, "Close signal?", f.x.Prompt(domain.Action{Tool: domain.ToolCloseWindow, Window: 22}), "control runes stripped")
	require.Equal(t, "Close window 99?", f.x.Prompt(domain.Action{Tool: domain.ToolCloseWindow, Window: 99}))
}

func TestHighlight(t *testing.T) {
	f := newActionFixture(t)
	f.h.EXPECT().Show(mock.Anything, domain.Highlight{Output: "DP-1", OutputW: 2048, OutputH: 1152, Rect: domain.Rect{X: 600, Y: 301, W: 640, H: 480}, Label: "here"}).Return(nil).Once()
	res, err := f.x.Run(t.Context(), domain.Action{Tool: domain.ToolHighlight, Window: 14, Label: "here"})
	require.NoError(t, err)
	require.Equal(t, "ok: highlighted window 14 on DP-1", res.Text)

	f.h.EXPECT().Show(mock.Anything, domain.Highlight{Output: "HDMI-A-1", OutputW: 1920, OutputH: 1080, Rect: domain.Rect{W: 1920, H: 1080}}).Return(nil).Once()
	_, err = f.x.Run(t.Context(), domain.Action{Tool: domain.ToolHighlight, Window: 20})
	require.NoError(t, err)
	require.Empty(t, f.dos(), "highlight sends no control request")
}

func TestHighlightRefusesWindowsOffScreen(t *testing.T) {
	for name, id := range map[string]uint64{"scrolled off": 13, "background tab": 12, "stashed": 15, "hidden workspace": 22, "under fullscreen": 21} {
		t.Run(name, func(t *testing.T) {
			f := newActionFixture(t) // no Show expected
			_, err := f.x.Run(t.Context(), domain.Action{Tool: domain.ToolHighlight, Window: id})
			require.ErrorIs(t, err, domain.ErrActionFailed)
			require.ErrorContains(t, err, "window not on screen; focus it first")
		})
	}
	f := newActionFixture(t)
	_, err := f.x.Run(t.Context(), domain.Action{Tool: domain.ToolHighlight, Window: 99})
	require.ErrorIs(t, err, domain.ErrStaleTarget)
}

// An area of a window that lies partly off its output must be on the
// output: nothing would show it.
func TestHighlightAreaOffOutput(t *testing.T) {
	f := newActionFixture(t, func(st *control.State) {
		for i, w := range st.Windows {
			if w.ID == 14 { // floating, DP-1 is 2048 wide
				st.Windows[i].Rect.X = 1800
			}
		}
	})
	c := desktopmocks.NewMockCapturer(t)
	f.x.looker = newLooker(c)
	releaseFrame(t, f.x.looker)
	// 640x480 logical at scale 1.25: an 800x600 buffer and image, so an
	// image pixel is 0.8 logical pixels.
	c.EXPECT().Toplevels(mock.Anything).Return([]capture.Toplevel{{ID: 1, Identifier: "neferwl-14-1"}}, nil).Once()
	c.EXPECT().Capture(mock.Anything, mock.Anything, mock.Anything).
		Run(fill(800, 600, func(int) [4]byte { return [4]byte{} })).Return(nil).Once()
	_, err := f.x.Run(t.Context(), domain.Action{Tool: domain.ToolLook, Window: 14})
	require.NoError(t, err)

	// x: 1800 + 400·0.8 = 2120, past the output's right edge: no Show.
	_, err = f.x.Run(t.Context(), domain.Action{Tool: domain.ToolHighlight, Window: 14, Area: &domain.Rect{X: 400, Y: 100, W: 100, H: 50}})
	require.ErrorIs(t, err, domain.ErrActionFailed)
	require.ErrorContains(t, err, "the area is off the window's output")

	// The part of the window on the output is highlighted: x 1800 + 200·0.8,
	// y 301 + 100·0.8.
	f.h.EXPECT().Show(mock.Anything, domain.Highlight{Output: "DP-1", OutputW: 2048, OutputH: 1152, Rect: domain.Rect{X: 1960, Y: 381, W: 80, H: 40}}).Return(nil).Once()
	_, err = f.x.Run(t.Context(), domain.Action{Tool: domain.ToolHighlight, Window: 14, Area: &domain.Rect{X: 200, Y: 100, W: 100, H: 50}})
	require.NoError(t, err)
}

func TestHighlightArea(t *testing.T) {
	f := newActionFixture(t)
	area := &domain.Rect{X: 125, Y: 250, W: 250, H: 50}
	_, err := f.x.Run(t.Context(), domain.Action{Tool: domain.ToolHighlight, Window: 10, Area: area})
	require.ErrorIs(t, err, domain.ErrActionFailed, "no look without vision")

	c := desktopmocks.NewMockCapturer(t)
	f.x.looker = newLooker(c)
	releaseFrame(t, f.x.looker)
	_, err = f.x.Run(t.Context(), domain.Action{Tool: domain.ToolHighlight, Window: 10, Area: area})
	require.ErrorIs(t, err, domain.ErrActionFailed, "no area before look")
	var logs bytes.Buffer
	f.x.log = zerowrap.New(zerowrap.Config{Level: "debug", Format: "json", Output: &logs})

	// Window 10 is 1024x1152 logical on DP-1 (scale 1.25): a 1270x1430 buffer
	// shows 1016x1144, inset (4, 4). Its 1.82 MP exceed the pixel budget, so
	// the image is 1010x1137: ratios 1270/1010 and 1430/1137 frame pixels,
	// about 1.0059 and 1.0062 logical pixels per image pixel.
	c.EXPECT().Toplevels(mock.Anything).Return([]capture.Toplevel{{ID: 1, Identifier: "neferwl-10-1"}}, nil).Once()
	c.EXPECT().Capture(mock.Anything, mock.Anything, mock.Anything).
		Run(fill(1270, 1430, func(int) [4]byte { return [4]byte{} })).Return(nil).Once()
	res, err := f.x.Run(t.Context(), domain.Action{Tool: domain.ToolLook, Window: 10})
	require.NoError(t, err)
	require.Equal(t, "image of window 10 attached (1010x1137 px)", res.Text)

	// x: 4 + 125·1270/1010/1.25 = 129.74 .. 4 + 375·1270/1010/1.25 = 381.23 → 129, 253 wide;
	// y: 4 + 250·1430/1137/1.25 = 255.54 .. 4 + 300·1430/1137/1.25 = 305.85 → 255, 51 high.
	f.h.EXPECT().Show(mock.Anything, domain.Highlight{Output: "DP-1", OutputW: 2048, OutputH: 1152, Rect: domain.Rect{X: 129, Y: 255, W: 253, H: 51}}).Return(nil).Once()
	_, err = f.x.Run(t.Context(), domain.Action{Tool: domain.ToolHighlight, Window: 10, Area: area})
	require.NoError(t, err)

	// Debug logs show the mapping inputs and the rectangle sent, never the image.
	require.Contains(t, logs.String(), `{"level":"debug","window":10,"output":"DP-1","scale":1.25,"window_rect":"`)
	require.Contains(t, logs.String(), `"frame":"1270x1430","image":"1010x1137","image_bytes":`)
	require.Contains(t, logs.String(), `"message":"desktop look"`)
	require.Contains(t, logs.String(), `"rect":"129,255 253x51","area":"125,250 250x50","frame":"1270x1430","image":"1010x1137"`)
	require.Contains(t, logs.String(), `"message":"desktop highlight"`)
	require.NotContains(t, logs.String(), "PNG")
}

func TestLook(t *testing.T) {
	f := newActionFixture(t)
	_, err := f.x.Run(t.Context(), domain.Action{Tool: domain.ToolLook, Window: 10})
	require.ErrorIs(t, err, domain.ErrActionFailed, "no capturer")

	f.x.looker = newLooker(desktopmocks.NewMockCapturer(t))
	_, err = f.x.Run(t.Context(), domain.Action{Tool: domain.ToolLook, Window: 99})
	require.ErrorIs(t, err, domain.ErrStaleTarget)
}
