//go:build e2e && unix

package e2e

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"image"
	"image/png"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	imv2 "bnema.dev/go-wayland-bindings/client/inputmethod"
	wlproto "bnema.dev/go-wayland-bindings/client/wayland"
	wlr "bnema.dev/go-wayland-bindings/client/wlrforeigntoplevelmanagement"
	"bnema.dev/libnefer/ai"
	"bnema.dev/libnefer/control"
	"bnema.dev/libnefer/control/unixsock"
	"bnema.dev/libnefer/session"
	"bnema.dev/libnefer/wayland"
	"bnema.dev/wlturbo/wl"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"

	"bnema.dev/nefervox/internal/adapters/desktop"
	"bnema.dev/nefervox/internal/adapters/highlight"
	"bnema.dev/nefervox/internal/adapters/planner"
	"bnema.dev/nefervox/internal/core"
	"bnema.dev/nefervox/internal/domain"
	aimocks "bnema.dev/nefervox/internal/mocks/ai"
	portsmocks "bnema.dev/nefervox/internal/mocks/ports"
	"bnema.dev/nefervox/internal/ports"
)

// ringColor is the highlight border colour, #ffb300.
var ringColor = [3]uint8{0xff, 0xb3, 0x00}

// testDesktop is an isolated session standing in for the user's desktop:
// window a is focused on workspace 1, window b waits on workspace 2.
type testDesktop struct {
	s       *session.Session
	c       *control.Client
	display string // absolute path of the session's Wayland socket
	a, b    uint64
}

func newDesktop(t *testing.T, ctx context.Context) *testDesktop {
	return newDesktopWithCommand(t, ctx, "foot")
}

func newDesktopWithCommand(t *testing.T, ctx context.Context, command string) *testDesktop {
	t.Helper()
	bin := requireTools(t)
	isolate(t)
	s, err := session.Start(ctx, session.Options{Bin: bin, Size: "1024x640", TTL: 2 * time.Minute})
	require.NoError(t, err)
	requireRemoved(t, s)
	t.Cleanup(func() { require.NoError(t, s.Close()) })
	c, err := s.Dial(ctx)
	require.NoError(t, err)
	t.Cleanup(func() { _ = c.Close() })
	d := &testDesktop{s: s, c: c, display: waylandSocket(t, s.RuntimeDir)}
	for _, mark := range []string{"a", "b"} {
		_, err := c.Do(ctx, "spawn --mark "+mark+" "+command,
			control.WithUntil(control.WindowMappedMark(mark)), control.Timeout(20*time.Second))
		require.NoError(t, err)
	}
	st, err := c.State(ctx)
	require.NoError(t, err)
	d.a, d.b = markedWindow(t, st, "a"), markedWindow(t, st, "b")
	rep, err := c.Do(ctx, "move-window-to-workspace 2", control.TargetWindow(d.b), control.Wait(control.Settled))
	require.NoError(t, err)
	require.Equal(t, d.a, rep.State.FocusedID())
	require.Equal(t, 2, window(t, rep.State, d.b).Workspace)
	return d
}

// waylandSocket returns the only Wayland socket in dir.
func waylandSocket(t *testing.T, dir string) string {
	t.Helper()
	paths, err := filepath.Glob(filepath.Join(dir, "wayland-*"))
	require.NoError(t, err)
	paths = slices.DeleteFunc(paths, func(p string) bool { return strings.HasSuffix(p, ".lock") })
	require.Len(t, paths, 1, "session Wayland sockets")
	return paths[0]
}

func markedWindow(t *testing.T, st control.State, mark string) uint64 {
	t.Helper()
	for _, w := range st.Windows {
		if slices.Contains(w.Marks, mark) {
			return w.ID
		}
	}
	t.Fatalf("no window with mark %q", mark)
	return 0
}

func window(t *testing.T, st control.State, id uint64) control.Window {
	t.Helper()
	for _, w := range st.Windows {
		if w.ID == id {
			return w
		}
	}
	t.Fatalf("no window %d", id)
	return control.Window{}
}

func (d *testDesktop) state(t *testing.T, ctx context.Context) control.State {
	t.Helper()
	st, err := d.c.State(ctx)
	require.NoError(t, err)
	return st
}

// await returns the first control state that satisfies ok. The executor follows
// Wayland, which NeferWL can update before its control state.
func (d *testDesktop) await(t *testing.T, ctx context.Context, what string, ok func(control.State) bool) control.State {
	t.Helper()
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	sub, err := unixsock.Subscribe(ctx, d.s.ID, control.WithRuntimeDir(d.s.RuntimeDir))
	require.NoError(t, err)
	defer func() { require.NoError(t, sub.Close()) }()
	for {
		ev, err := sub.Next(ctx)
		require.NoError(t, err, "waiting for %s", what)
		if (ev.Kind == control.EventReset || ev.Kind == control.EventState) && ok(ev.State) {
			return ev.State
		}
	}
}

// awaitFocus waits for window id to be focused on workspace ws.
func (d *testDesktop) awaitFocus(t *testing.T, ctx context.Context, id uint64, ws int) {
	t.Helper()
	d.await(t, ctx, fmt.Sprintf("window %d focused on workspace %d", id, ws), func(st control.State) bool {
		return st.FocusedID() == id && len(st.Outputs) == 1 && st.Outputs[0].Active == ws
	})
}

// awaitClosed waits for window id to leave the control state.
func (d *testDesktop) awaitClosed(t *testing.T, ctx context.Context, id uint64) control.State {
	t.Helper()
	return d.await(t, ctx, fmt.Sprintf("window %d closed", id), func(st control.State) bool {
		return !slices.ContainsFunc(st.Windows, func(w control.Window) bool { return w.ID == id })
	})
}

func (d *testDesktop) executors(t *testing.T) desktop.Executors {
	t.Helper()
	hl := highlight.NewLazy(d.display)
	cap := desktop.NewWaylandOutputCapture(d.display)
	t.Cleanup(func() { require.NoError(t, hl.Close()); require.NoError(t, cap.Close()) })
	return desktop.Executors{Opts: desktop.Options{Display: d.display, NeferWL: desktop.NeferWLOptions{SessionID: d.s.ID, RuntimeDir: d.s.RuntimeDir}, Highlighter: hl, Capture: cap}}
}

// The public brief exposes the executor's local IDs, not control IDs.
func briefWindows(t *testing.T, brief string) (focused, other uint64) {
	t.Helper()
	for line := range strings.SplitSeq(brief, "\n") {
		var id uint64
		var app string
		if _, err := fmt.Sscanf(line, "- %d %q", &id, &app); err != nil || app != "foot" {
			continue
		}
		if strings.HasSuffix(line, ", focused") {
			require.Zero(t, focused)
			focused = id
		} else {
			require.Zero(t, other)
			other = id
		}
	}
	require.NotZero(t, focused, brief)
	require.NotZero(t, other, brief)
	return
}

func call(id, name, args string) ai.ToolCallEvent {
	return ai.ToolCallEvent{Call: ai.ToolCall{ID: id, Name: name, Args: []byte(args)}}
}

func testContext(t *testing.T) context.Context {
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	t.Cleanup(cancel)
	return ctx
}

// isRing reports whether the pixel at x,y is the ring colour, ±8 per channel.
func isRing(img image.Image, x, y int) bool {
	r, g, b, _ := img.At(x, y).RGBA()
	for i, v := range []uint32{r >> 8, g >> 8, b >> 8} {
		if diff := int(v) - int(ringColor[i]); diff < -8 || diff > 8 {
			return false
		}
	}
	return true
}

// ringWait bounds awaitRing. Under load the ring took up to 12 shots and 1 s
// to show in 300 runs.
const ringWait = 5 * time.Second

// awaitRing checks that the ring's left border shows at the middle of rect.
// The ring's 3px stroke starts 6px outside rect, or at the output's edge.
// Each shot waits for the next presented frame, but nothing tells when the
// ring is in one: Show returns once the layer surface exists, the
// highlighter draws its first frame after configure and dmabuf feedback, and
// the control state lists no layer surfaces. So it takes shots, one presented
// frame apart, until the ring shows.
func (d *testDesktop) awaitRing(t *testing.T, ctx context.Context, output string, rect domain.Rect) {
	t.Helper()
	x, y := max(rect.X-5, 1), rect.Y+rect.H/2
	var last string
	shotsTaken := 0
	for began := time.Now(); time.Since(began) < ringWait; shotsTaken++ {
		shots, err := d.c.Shot(ctx, []string{output}, true, 10*time.Second)
		require.NoError(t, err)
		require.Len(t, shots, 1)
		img, err := png.Decode(bytes.NewReader(shots[0].PNG))
		require.NoError(t, err)
		if isRing(img, x, y) {
			return
		}
		last = fmt.Sprint(img.At(x, y))
	}
	t.Fatalf("no ring at %d,%d after %d shots: last pixel %s", x, y, shotsTaken, last)
}

func TestDesktopStandardProtocols(t *testing.T) {
	ctx := testContext(t)
	d := newDesktop(t, ctx)
	ex := d.executors(t)
	x, err := ex.Open(ctx, true)
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, x.Close()) })
	require.True(t, x.Vision())
	st := d.state(t, ctx)
	require.Len(t, st.Outputs, 1)
	out := st.Outputs[0]
	brief := x.Brief()
	require.Contains(t, brief, "- "+out.Name+", focused: workspaces 1 (active), 2")
	require.NotContains(t, brief, "takeover detection is limited")
	a, b := briefWindows(t, brief)
	run := func(tool domain.ToolName, action domain.Action) domain.ToolResult {
		t.Helper()
		action.Tool = tool
		res, err := x.Run(ctx, action)
		require.NoError(t, err, "%s", tool)
		return res
	}
	res := run(domain.ToolFocusWindow, domain.Action{Window: b})
	require.Contains(t, res.Text, fmt.Sprintf("focused %d", b))
	d.awaitFocus(t, ctx, d.b, 2)
	run(domain.ToolFocusWorkspace, domain.Action{Workspace: 1})
	d.awaitFocus(t, ctx, d.a, 1)
	for _, fullscreen := range []bool{true, false} {
		run(domain.ToolToggleFullscreen, domain.Action{Window: a})
		d.await(t, ctx, fmt.Sprintf("fullscreen %t", fullscreen), func(st control.State) bool {
			return window(t, st, d.a).Fullscreen == fullscreen
		})
	}
	res = run(domain.ToolLook, domain.Action{})
	img, err := png.Decode(bytes.NewReader(res.Image))
	require.NoError(t, err)
	w, h := img.Bounds().Dx(), img.Bounds().Dy()
	require.Positive(t, min(w, h))
	require.LessOrEqual(t, max(w, h), 1568)
	require.Equal(t, w*640, h*1024)
	area := domain.Rect{X: w / 4, Y: h / 4, W: w / 4, H: h / 4}
	run(domain.ToolHighlight, domain.Action{Area: &area, Label: "test"})
	d.awaitRing(t, ctx, out.Name, domain.Rect{X: out.Width / 4, Y: out.Height / 4, W: out.Width / 4, H: out.Height / 4})
	run(domain.ToolCloseWindow, domain.Action{Window: a})
	d.awaitClosed(t, ctx, d.a)
}

// inputMethod is a zwp_input_method_v2 client on the isolated session. NeferWL
// reports its committed text as user input that is not virtual, the same as
// a physical keyboard: it stands in for the user.
type inputMethod struct {
	conn  *wayland.Conn
	im    *imv2.InputMethod
	dones atomic.Uint32
}

func newInputMethod(t *testing.T, ctx context.Context, display string) *inputMethod {
	t.Helper()
	conn, err := wayland.Connect(ctx, display)
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, conn.Close()) })
	seat, _, err := conn.Bind(wlproto.SeatInterface, 1, wlproto.NewSeat)
	require.NoError(t, err)
	mgr, _, err := conn.Bind(imv2.InputMethodManagerInterface, 1, imv2.NewInputMethodManager)
	require.NoError(t, err)
	m := &inputMethod{conn: conn}
	m.im, err = mgr.GetInputMethod(seat)
	require.NoError(t, err)
	var unavailable atomic.Bool
	m.im.OnDone(func() { m.dones.Add(1) })
	m.im.OnUnavailable(func() { unavailable.Store(true) })
	// The first roundtrip binds the input method, the second receives the
	// activation for the focused terminal's text input.
	require.NoError(t, conn.Roundtrip())
	require.NoError(t, conn.Roundtrip())
	require.False(t, unavailable.Load(), "input method unavailable")
	require.NotZero(t, m.dones.Load(), "no text input to commit to")
	return m
}

// commit types text as the user would through an input method.
func (m *inputMethod) commit(text string) error {
	if err := m.im.CommitString(text); err != nil {
		return err
	}
	if err := m.im.Commit(m.dones.Load()); err != nil {
		return err
	}
	return m.conn.Roundtrip()
}

// userPointer moves a separate zwlr_virtual_pointer_v1 client on the isolated
// session. Explicit environment: the client reaches only that session.
func userPointer(t *testing.T, ctx context.Context, d *testDesktop, bin string) {
	t.Helper()
	cmd := exec.CommandContext(ctx, bin, "pointer", "abs", "0.25", "0.5")
	cmd.Env = []string{
		"PATH=" + os.Getenv("PATH"),
		"XDG_RUNTIME_DIR=" + d.s.RuntimeDir,
		"WAYLAND_DISPLAY=" + filepath.Base(d.display),
	}
	out, err := cmd.CombinedOutput()
	require.NoError(t, err, "pointer client: %s", out)
}

// requireTakeover waits on the executor's own guard.
func requireTakeover(t *testing.T, ctx context.Context, x ports.Executor) {
	t.Helper()
	select {
	case <-x.Lost():
	case <-ctx.Done():
		t.Fatal("no takeover after user input")
	}
	require.ErrorIs(t, x.LossErr(), domain.ErrUserTakeover)
}

// requireTagging skips unless the session's NeferWL advertises virtual input
// tagging in its hello. Once advertised, missing tagging fails the test.
func requireTagging(t *testing.T, d *testDesktop) {
	t.Helper()
	if !d.c.Hello().TagsVirtualInput() {
		t.Skip("NeferWL does not advertise virtual input tagging")
	}
}

// subscribeInput follows the session's input events on a subscription of
// its own, to check how the server classifies each input.
func subscribeInput(t *testing.T, ctx context.Context, d *testDesktop) <-chan control.Event {
	t.Helper()
	sub, err := unixsock.Subscribe(ctx, d.s.ID, control.WithRuntimeDir(d.s.RuntimeDir))
	require.NoError(t, err)
	t.Cleanup(func() { _ = sub.Close() })
	events := make(chan control.Event, 16)
	go func() {
		defer close(events)
		for {
			ev, err := sub.Next(ctx)
			if err != nil || ev.Kind == control.EventEnd {
				return
			}
			if ev.Kind == control.EventInput {
				select {
				case events <- ev:
				case <-ctx.Done():
					return
				}
			}
		}
	}()
	return events
}

// nextInput returns the next input event, failing if the stream ended.
func nextInput(inputs <-chan control.Event) (control.Event, error) {
	ev, ok := <-inputs
	if !ok {
		return control.Event{}, errors.New("input stream ended")
	}
	return ev, nil
}

// awaitPlainInput skips virtual events, such as the agent's own typing, up to
// the first plain one.
func awaitPlainInput(inputs <-chan control.Event) error {
	for {
		ev, err := nextInput(inputs)
		if err != nil || !ev.Virtual {
			return err
		}
	}
}

// Another program's virtual pointer does not stop the agent; input the
// server reports as plain, here an input method's text, does.
func TestDesktopTakeover(t *testing.T) {
	ctx := testContext(t)
	d := newDesktopWithCommand(t, ctx, "foot env ENV=/dev/null HISTFILE=/dev/null /bin/sh")
	requireTagging(t, d)
	bin := requireTools(t)
	inputs := subscribeInput(t, ctx, d)
	x, err := d.executors(t).Open(ctx, false)
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, x.Close()) })
	a, _ := briefWindows(t, x.Brief())
	// The window gesture arms the guard without a quiet period.
	_, err = x.Run(ctx, domain.Action{Tool: domain.ToolToggleFullscreen, Window: a})
	require.NoError(t, err)
	userPointer(t, ctx, d, bin)
	ev, err := nextInput(inputs)
	require.NoError(t, err)
	require.True(t, ev.Virtual, "NeferWL advertises tagging but reported a virtual pointer as plain input")
	// Barrier, best effort: the observer has the pointer's event, so the
	// executor's own stream has it at about the same time. One more executor
	// round, a focus on the window that already has it, must find the guard
	// untripped. Without a production hook nothing proves the guard has read
	// that line yet; the unit tests check that virtual input never trips.
	_, err = x.Run(ctx, domain.Action{Tool: domain.ToolFocusWindow, Window: a})
	require.NoError(t, err, "a virtual pointer stopped the agent")
	require.NoError(t, x.LossErr())
	ime := newInputMethod(t, ctx, d.display)
	require.NoError(t, ime.commit("z"))
	ev, err = nextInput(inputs)
	require.NoError(t, err)
	require.False(t, ev.Virtual, "input-method text must be reported as plain input")
	// The executor's stream carries the same events in the same order: the
	// pointer's, then the input method's. Its guard stops only on the second.
	requireTakeover(t, ctx, x)
	_, err = x.Run(ctx, domain.Action{Tool: domain.ToolToggleFullscreen, Window: a})
	require.ErrorIs(t, err, domain.ErrUserTakeover)
	require.True(t, window(t, d.state(t, ctx), d.a).Fullscreen, "the action after takeover did not run")
}

// The user's input stops the agent during its own typing: type_text returns
// early with ErrUserTakeover.
func TestDesktopTakeoverWhileTyping(t *testing.T) {
	ctx := testContext(t)
	d := newDesktopWithCommand(t, ctx, "foot env ENV=/dev/null HISTFILE=/dev/null /bin/sh")
	requireTagging(t, d)
	inputs := subscribeInput(t, ctx, d)
	ime := newInputMethod(t, ctx, d.display)
	ex := d.executors(t)
	ex.Opts.Hands = "yolo"
	x, err := ex.Open(ctx, true)
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, x.Close()) })
	_, err = x.Run(ctx, domain.Action{Tool: domain.ToolLook})
	require.NoError(t, err)
	// Many distinct runes need a keymap upload, a compositor roundtrip,
	// every 200 runes, which keeps the typing going long enough.
	var text []rune
	for i := range 4096 {
		text = append(text, typingRunes[i%len(typingRunes)])
	}
	userErr := make(chan error, 1)
	go func() {
		// The first input the server reports is the agent's own typing.
		ev, err := nextInput(inputs)
		switch {
		case err != nil:
			userErr <- err
		case !ev.Virtual:
			userErr <- errors.New("NeferWL advertises tagging but reported the agent's typing as plain input")
		default:
			if err := ime.commit("z"); err != nil {
				userErr <- err
				return
			}
			userErr <- awaitPlainInput(inputs)
		}
	}()
	_, err = x.Run(ctx, domain.Action{Tool: domain.ToolTypeText, Text: string(text)})
	require.NoError(t, <-userErr)
	require.ErrorIs(t, err, domain.ErrUserTakeover, "type_text returns early")
	requireTakeover(t, ctx, x)
}

// typingRunes are Latin Extended and Cyrillic letters the terminal shows.
var typingRunes = func() []rune {
	var runes []rune
	for r := rune(0x100); r < 0x250; r++ {
		runes = append(runes, r)
	}
	for r := rune(0x410); r < 0x450; r++ {
		runes = append(runes, r)
	}
	return runes
}()

func TestDesktopAgentConfirm(t *testing.T) {
	ctx := testContext(t)
	d := newDesktop(t, ctx)
	ex := d.executors(t)
	chat := aimocks.NewMockChat(t)
	confirm := portsmocks.NewMockConfirmer(t)
	confirm.EXPECT().Confirm(mock.Anything, domain.ConfirmRequest{Prompt: "Close foot?"}).Return(true, nil).Once()
	chat.EXPECT().Stream(mock.Anything, mock.Anything).RunAndReturn(func(_ context.Context, r ai.ChatRequest) (<-chan ai.Event, error) {
		for _, msg := range r.Messages {
			for _, part := range msg.Parts {
				if text, ok := part.(ai.Text); ok && strings.Contains(text.Text, "Desktop state.") {
					_, id := briefWindows(t, text.Text)
					return stream(call("close", "close_window", fmt.Sprintf(`{"window":%d}`, id)), call("finish", "finish", `{"summary":"Closed the other terminal.","title":"Terminal closed"}`), ai.Done{}), nil
				}
			}
		}
		t.Fatal("missing desktop brief")
		return nil, nil
	}).Once()
	a := &core.Agent{Planner: &planner.Planner{Chat: chat, Provider: ai.ChatGPT, Model: "m"}, Modes: map[domain.CommandMode]ports.Executors{domain.ModeDesktop: ex}, Confirm: confirm}
	res, err := a.Submit(ctx, domain.ModeDesktop, "Close the other terminal")
	require.NoError(t, err)
	require.Equal(t, "Closed the other terminal.", res.Summary)
	st := d.awaitClosed(t, ctx, d.b)
	require.Len(t, st.Windows, 1)
	require.Equal(t, d.a, st.FocusedID())
}

func TestDesktopPointerFollowMouse(t *testing.T) {
	ctx := testContext(t)
	bin := requireTools(t)
	// libnefer/session supplies a private config but has no config override.
	wrapper := filepath.Join(t.TempDir(), "neferwl")
	require.NoError(t, os.WriteFile(wrapper, []byte(`#!/bin/sh
if [ "$1" = session ] && [ "$2" = new ]; then
    config_next=no
    for arg do
        if [ "$config_next" = yes ]; then
            [ -f "$arg" ] || exit 1
            printf 'focus.follow-mouse = on\n' >> "$arg" || exit 1
            exec "$NEFERVOX_TEST_NEFERWL" "$@"
        fi
        [ "$arg" != --config ] || config_next=yes
    done
    echo "missing --config file" >&2
    exit 1
fi
exec "$NEFERVOX_TEST_NEFERWL" "$@"
`), 0700))
	t.Setenv("NEFERVOX_TEST_NEFERWL", bin)
	t.Setenv("NEFERWL_BIN", wrapper)
	// The harness spawns foot inside the private session (no inherited
	// desktop socket). Keep the compositor's spawn-mark environment intact.
	d := newDesktop(t, ctx)
	_, err := d.c.Do(ctx, "move-window-to-workspace 1", control.TargetWindow(d.b), control.Wait(control.Settled))
	require.NoError(t, err)
	require.Equal(t, d.a, d.state(t, ctx).FocusedID())
	// Move without clicking so click-to-focus cannot make this check pass.
	for _, point := range []struct {
		x    int
		mark string
		id   uint64
	}{{256, "a", d.a}, {768, "b", d.b}, {256, "a", d.a}} {
		rep, err := d.c.PointerMove(ctx, point.x, 320,
			control.WithUntil(control.FocusedMark(point.mark)), control.Timeout(time.Second))
		require.NoError(t, err)
		require.Equal(t, point.id, rep.State.FocusedID())
	}
	sub, err := unixsock.Subscribe(ctx, d.s.ID, control.WithRuntimeDir(d.s.RuntimeDir))
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, sub.Close()) })
	initial, err := sub.Next(ctx)
	require.NoError(t, err)
	require.Equal(t, control.EventReset, initial.Kind)
	require.Equal(t, d.a, initial.State.FocusedID())

	ex := d.executors(t)
	ex.Opts.Hands = "confirm"
	chat := aimocks.NewMockChat(t)
	confirm := portsmocks.NewMockConfirmer(t)
	confirm.EXPECT().Confirm(mock.Anything, domain.ConfirmRequest{Prompt: fmt.Sprintf(`Let the agent click and type on screen %s (focused: "foot")?`, initial.State.Output)}).Return(true, nil).Once()
	first := chat.EXPECT().Stream(mock.Anything, mock.Anything).Return(stream(
		call("look", "look", `{}`),
		call("left", "click", `{"x":256,"y":320}`),
		call("right", "click", `{"x":768,"y":320}`),
		call("scroll", "scroll", `{"x":768,"y":320,"dy":1}`),
		ai.Done{},
	), nil).Once()
	chat.EXPECT().Stream(mock.Anything, mock.Anything).RunAndReturn(func(_ context.Context, req ai.ChatRequest) (<-chan ai.Event, error) {
		seen := map[string]bool{}
		for _, msg := range req.Messages {
			for _, part := range msg.Parts {
				if result, ok := part.(ai.ToolResult); ok {
					require.False(t, result.IsError, "%s: %v", result.CallID, result.Parts)
					seen[result.CallID] = true
				}
			}
		}
		for _, id := range []string{"look", "left", "right", "scroll"} {
			require.True(t, seen[id], id)
		}
		return stream(call("finish", "finish", `{"summary":"Clicked both windows.","title":"Windows clicked"}`), ai.Done{}), nil
	}).Once().NotBefore(first)
	a := &core.Agent{Planner: &planner.Planner{Chat: chat, Provider: ai.ChatGPT, Model: "m"}, Modes: map[domain.CommandMode]ports.Executors{domain.ModeDesktop: ex}, Confirm: confirm}
	result, err := a.Submit(ctx, domain.ModeDesktop, "Click both terminals and scroll in the second")
	require.NoError(t, err)
	require.Equal(t, "Clicked both windows.", result.Summary)
	require.Equal(t, d.b, d.state(t, ctx).FocusedID())
	for {
		ev, err := sub.Next(ctx)
		require.NoError(t, err)
		require.Contains(t, []control.EventKind{control.EventState, control.EventInput}, ev.Kind)
		if ev.Kind == control.EventState && ev.Changed&control.ChangeFocus != 0 {
			t.Logf("first compositor focus change: %d → %d (skipped %d revisions)", d.a, ev.State.FocusedID(), ev.Skipped())
			require.Equal(t, d.b, ev.State.FocusedID())
			break
		}
	}
}

func TestDesktopKeyboard(t *testing.T) {
	ctx := testContext(t)
	// Use a predictable shell without startup scripts or disk history.
	d := newDesktopWithCommand(t, ctx, "foot env ENV=/dev/null HISTFILE=/dev/null /bin/sh")
	ex := d.executors(t)
	ex.Opts.Hands = "yolo"
	title := watchTitle(t, ctx, d.display, "nvx-typed")
	x, err := ex.Open(ctx, true)
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, x.Close()) })
	for _, a := range []domain.Action{{Tool: domain.ToolLook}, {Tool: domain.ToolTypeText, Text: `printf '\033]2;nvx-typed\007'`}, {Tool: domain.ToolPressKey, Keys: "return"}} {
		_, err := x.Run(ctx, a)
		require.NoError(t, err, "%s", a.Tool)
	}
	awaitTitle(t, ctx, title)
}

func watchTitle(t *testing.T, ctx context.Context, display, want string) <-chan struct{} {
	t.Helper()
	// The control Window type has no title. Listen for OSC-2's effect on
	// the isolated session's foreign-toplevel protocol instead.
	conn, err := wayland.Connect(ctx, display)
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, conn.Close()) })
	title := make(chan struct{}, 1)
	_, _, err = conn.Bind(wlr.ForeignToplevelManagerInterface, 3, func(c *wl.Context) *wlr.ForeignToplevelManager {
		m := wlr.NewForeignToplevelManager(c)
		m.OnToplevel(func(h *wlr.ForeignToplevelHandle) {
			h.OnTitle(func(s string) {
				if s == want {
					select {
					case title <- struct{}{}:
					default:
					}
				}
			})
		})
		return m
	})
	require.NoError(t, err)
	return title
}

func awaitTitle(t *testing.T, ctx context.Context, title <-chan struct{}) {
	t.Helper()
	wait, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	select {
	case <-title:
	case <-wait.Done():
		t.Fatal("foot did not publish the OSC-2 title")
	}
}

func TestDesktopAgentHands(t *testing.T) {
	ctx := testContext(t)
	d := newDesktopWithCommand(t, ctx, "foot env ENV=/dev/null HISTFILE=/dev/null /bin/sh")
	ex := d.executors(t)
	ex.Opts.Hands = "confirm"
	chat := aimocks.NewMockChat(t)
	confirm := portsmocks.NewMockConfirmer(t)
	prompt := fmt.Sprintf(`Let the agent click and type on screen %s (focused: "foot")?`, d.state(t, ctx).Output)
	confirm.EXPECT().Confirm(mock.Anything, domain.ConfirmRequest{Prompt: prompt}).Return(true, nil).Once()
	chat.EXPECT().Stream(mock.Anything, mock.Anything).RunAndReturn(func(_ context.Context, r ai.ChatRequest) (<-chan ai.Event, error) {
		for _, msg := range r.Messages {
			for _, part := range msg.Parts {
				if text, ok := part.(ai.Text); ok && strings.Contains(text.Text, "Desktop state.") {
					_, other := briefWindows(t, text.Text)
					return stream(call("look1", "look", `{}`), call("click", "click", `{"x":512,"y":320}`), call("type1", "type_text", `{"text":"hello"}`), call("focus", "focus_window", fmt.Sprintf(`{"window":%d}`, other)), call("look2", "look", `{}`), call("type2", "type_text", `{"text":"world"}`), ai.Done{}), nil
				}
			}
		}
		t.Fatal("missing desktop brief")
		return nil, nil
	}).Once()
	chat.EXPECT().Stream(mock.Anything, mock.Anything).RunAndReturn(func(_ context.Context, r ai.ChatRequest) (<-chan ai.Event, error) {
		seen := map[string]bool{}
		for _, msg := range r.Messages {
			for _, part := range msg.Parts {
				if result, ok := part.(ai.ToolResult); ok {
					require.False(t, result.IsError, "%s: %v", result.CallID, result.Parts)
					seen[result.CallID] = true
				}
			}
		}
		for _, id := range []string{"click", "type1", "focus", "type2"} {
			require.True(t, seen[id], id)
		}
		return stream(call("done", "finish", `{"summary":"Typed in both windows.","title":"Text entered"}`), ai.Done{}), nil
	}).Once().NotBefore(chat.ExpectedCalls[0])
	a := &core.Agent{Planner: &planner.Planner{Chat: chat, Provider: ai.ChatGPT, Model: "m"}, Modes: map[domain.CommandMode]ports.Executors{domain.ModeDesktop: ex}, Confirm: confirm}
	result, err := a.Submit(ctx, domain.ModeDesktop, "Click and type in this terminal, then type in the other one")
	require.NoError(t, err)
	require.Equal(t, "Typed in both windows.", result.Summary)
	require.Equal(t, d.b, d.state(t, ctx).FocusedID())
}

func TestDesktopAgentSteps(t *testing.T) {
	ctx := testContext(t)
	d := newDesktopWithCommand(t, ctx, "foot env ENV=/dev/null HISTFILE=/dev/null /bin/sh")
	title := watchTitle(t, ctx, d.display, "nvx-steps")
	chat := aimocks.NewMockChat(t)
	confirm := portsmocks.NewMockConfirmer(t)
	confirm.EXPECT().Confirm(mock.Anything, domain.ConfirmRequest{Prompt: fmt.Sprintf(`Let the agent click and type on screen %s (focused: "foot")?`, d.state(t, ctx).Output)}).Return(true, nil).Once()
	first := chat.EXPECT().Stream(mock.Anything, mock.Anything).RunAndReturn(func(_ context.Context, r ai.ChatRequest) (<-chan ai.Event, error) {
		for _, msg := range r.Messages {
			for _, part := range msg.Parts {
				if text, ok := part.(ai.Text); ok && strings.Contains(text.Text, "Desktop state.") {
					id, _ := briefWindows(t, text.Text)
					args := fmt.Sprintf(`{"actions":[{"tool":"focus_window","args":{"window":%d}},{"tool":"click","args":{"x":512,"y":320}},{"tool":"type_text","args":{"text":%q}},{"tool":"press_key","args":{"keys":"return"}}]}`, id, `printf '\033]2;nvx-steps\007'`)
					return stream(call("look", "look", `{}`), call("chain", "steps", args), ai.Done{}), nil
				}
			}
		}
		t.Fatal("missing desktop brief")
		return nil, nil
	}).Once()
	chat.EXPECT().Stream(mock.Anything, mock.Anything).RunAndReturn(func(_ context.Context, r ai.ChatRequest) (<-chan ai.Event, error) {
		for _, msg := range r.Messages {
			for _, part := range msg.Parts {
				if res, ok := part.(ai.ToolResult); ok && res.CallID == "chain" {
					require.False(t, res.IsError, "%v", res.Parts)
					require.Contains(t, res.Parts[0].(ai.Text).Text, "4 ok: pressed return")
					return stream(call("done", "finish", `{"summary":"Changed the title.","title":"Title changed"}`), ai.Done{}), nil
				}
			}
		}
		t.Fatal("missing steps result")
		return nil, nil
	}).Once().NotBefore(first)
	a := &core.Agent{Planner: &planner.Planner{Chat: chat, Provider: ai.ChatGPT, Model: "m"}, Modes: map[domain.CommandMode]ports.Executors{domain.ModeDesktop: d.executors(t)}, Confirm: confirm}
	result, err := a.Submit(ctx, domain.ModeDesktop, "Change this terminal's title")
	require.NoError(t, err)
	require.Equal(t, "Changed the title.", result.Summary)
	awaitTitle(t, ctx, title)
}

func TestDesktopAgentAutonomy(t *testing.T) {
	ctx := testContext(t)
	t.Setenv("XDG_DATA_HOME", t.TempDir())
	t.Setenv("XDG_DATA_DIRS", t.TempDir())
	d := newDesktop(t, ctx) // Starts an isolated headless session and clears WAYLAND_DISPLAY.
	chat := aimocks.NewMockChat(t)

	var script []ai.ToolCallEvent
	for i := 1; i <= 20; i++ {
		script = append(script, call(fmt.Sprintf("look-%d", i), "look", `{}`))
		if i%4 == 0 {
			script = append(script, call(fmt.Sprintf("zoom-%d", i/4), "zoom", `{"x":10,"y":20,"w":120,"h":80}`))
		}
		if i%5 == 0 {
			script = append(script, call(fmt.Sprintf("steps-%d", i/5), "steps", `{"actions":[{"tool":"focus_workspace","args":{"workspace":"current"}}]}`))
		}
	}
	script = append(script, call("done", "finish", `{"summary":"Inspected the desktop.","title":"Desktop inspection"}`))
	require.Len(t, script, 30)

	turn := 0
	chat.EXPECT().Stream(mock.Anything, mock.Anything).RunAndReturn(func(_ context.Context, req ai.ChatRequest) (<-chan ai.Event, error) {
		require.Less(t, turn, len(script))
		var imageIDs, resultIDs []string
		for _, msg := range req.Messages {
			var resultID string
			for _, part := range msg.Parts {
				switch p := part.(type) {
				case ai.ToolResult:
					require.Empty(t, resultID, "one tool call per scripted turn")
					resultID = p.CallID
					resultIDs = append(resultIDs, resultID)
					require.False(t, p.IsError, "%s: %v", resultID, p.Parts)
				case ai.Image:
					require.NotEmpty(t, resultID)
					require.NotEmpty(t, p.Data)
					imageIDs = append(imageIDs, resultID)
				}
			}
		}
		require.Len(t, resultIDs, turn)
		var newestLook string
		for i, event := range script[:turn] {
			require.Equal(t, event.Call.ID, resultIDs[i])
			if event.Call.Name == "look" {
				newestLook = event.Call.ID
			}
		}
		require.LessOrEqual(t, len(imageIDs), 3, "turn %d", turn+1)
		if newestLook != "" {
			require.Contains(t, imageIDs, newestLook, "turn %d", turn+1)
		} else {
			require.Empty(t, imageIDs)
		}
		event := script[turn]
		turn++
		return stream(event, ai.Done{}), nil
	}).Times(len(script))

	a := &core.Agent{Planner: &planner.Planner{Chat: chat, Provider: ai.ChatGPT, Model: "m"}, Modes: map[domain.CommandMode]ports.Executors{domain.ModeDesktop: d.executors(t)}}
	result, err := a.Submit(ctx, domain.ModeDesktop, "Inspect this desktop and report what you saw")
	require.NoError(t, err)
	require.Equal(t, len(script), turn)
	require.Equal(t, domain.CommandResult{Summary: "Inspected the desktop.", Title: "Desktop inspection", Report: true}, result)
	require.Equal(t, d.a, d.state(t, ctx).FocusedID())
}
