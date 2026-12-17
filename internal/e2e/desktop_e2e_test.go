//go:build e2e && unix

package e2e

import (
	"bytes"
	"context"
	"fmt"
	"image"
	"image/png"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"bnema.dev/libnefer/ai"
	"bnema.dev/libnefer/control"
	"bnema.dev/libnefer/session"
	"bnema.dev/neferclient"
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
	bin     string
	s       *session.Session
	c       *control.Client
	display string // absolute path of the session's Wayland socket
	a, b    uint64
}

func newDesktop(t *testing.T, ctx context.Context) *testDesktop {
	t.Helper()
	bin := requireTools(t)
	isolate(t)
	before := roots(t)
	t.Cleanup(func() { require.Empty(t, newRoots(t, before), "leaked session roots") })
	s, err := session.Start(ctx, session.Options{Bin: bin, Size: "1024x640", TTL: 2 * time.Minute})
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, s.Close()) })
	c, err := s.Dial(ctx)
	require.NoError(t, err)
	t.Cleanup(func() { _ = c.Close() })
	d := &testDesktop{bin: bin, s: s, c: c, display: waylandSocket(t, s.RuntimeDir)}
	for _, mark := range []string{"a", "b"} {
		_, err := c.Do(ctx, "spawn --mark "+mark+" foot",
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

// agent returns a desktop agent on d whose model is chat. The highlight
// stays a minute after success so a shot can see it.
func (d *testDesktop) agent(t *testing.T, chat *aimocks.MockChat, confirm ports.Confirmer) *core.Agent {
	t.Helper()
	hl := highlight.NewLazy(d.display)
	t.Cleanup(func() { require.NoError(t, hl.Close()) })
	return &core.Agent{
		Planner: &planner.Planner{Chat: chat, Provider: ai.ChatGPT, Model: "m"},
		Modes: map[domain.CommandMode]ports.Executors{
			domain.ModeDesktop: desktop.Executors{Opts: desktop.Options{
				SessionID: d.s.ID, RuntimeDir: d.s.RuntimeDir, Display: d.display,
				Highlighter: hl, Linger: time.Minute,
			}},
		},
		Confirm: confirm,
	}
}

func call(id, name, args string) ai.ToolCallEvent {
	return ai.ToolCallEvent{Call: ai.ToolCall{ID: id, Name: name, Args: []byte(args)}}
}

func onWindow(id uint64, extra string) string {
	return fmt.Sprintf(`{"window":%d%s}`, id, extra)
}

// scripted makes the model send first, then wait. ready closes once every
// first action has run. If the command keeps going, the model sends the
// event from follow and ends its turn. If the command stops, the model still
// sends after: it must not run.
func scripted(chat *aimocks.MockChat, after ai.Event, first ...ai.Event) (ready <-chan struct{}, follow chan<- ai.Event) {
	acted := make(chan struct{})
	next := make(chan ai.Event, 1)
	chat.EXPECT().Stream(mock.Anything, mock.Anything).RunAndReturn(func(ctx context.Context, _ ai.ChatRequest) (<-chan ai.Event, error) {
		out := make(chan ai.Event)
		go func() {
			// The planner reads every event until the channel closes, so
			// plain sends never block for good.
			defer close(out)
			for _, e := range first {
				out <- e
			}
			// Sent after the previous call was handled: its action has run.
			out <- ai.TextDelta{Text: "planned"}
			close(acted)
			select {
			case e := <-next:
				out <- e
				out <- ai.Done{}
			case <-ctx.Done():
				if after != nil {
					out <- after
				}
				out <- ai.Done{Err: ctx.Err()}
			}
		}()
		return out, nil
	}).Once()
	return acted, next
}

func submit(t *testing.T, ctx context.Context, a *core.Agent, text string) <-chan error {
	t.Helper()
	ctx, cancel := context.WithCancel(ctx)
	done := make(chan error, 1)
	go func() {
		defer close(done)
		_, err := a.Submit(ctx, domain.ModeDesktop, text)
		done <- err
	}()
	t.Cleanup(func() {
		cancel()
		<-done // Join Submit even if an assertion fails first.
	})
	return done
}

func await(t *testing.T, ctx context.Context, ready <-chan struct{}, done <-chan error) {
	t.Helper()
	select {
	case <-ready:
	case err := <-done:
		t.Fatalf("agent ended early: %v", err)
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
}

func result(t *testing.T, ctx context.Context, done <-chan error) error {
	t.Helper()
	select {
	case err := <-done:
		return err
	case <-ctx.Done():
		t.Fatal(ctx.Err())
		return nil
	}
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

// ringShots caps the shots awaitRing takes. The ring needed one or two in
// measured runs.
const ringShots = 10

// awaitRing checks that the ring's left border shows at the middle of rect.
// The ring's 3px stroke starts 6px outside rect, or at the output's edge.
// Each shot waits for the next presented frame, but nothing tells when the
// ring is in one: Show returns once the layer surface exists, the
// highlighter draws its first frame after configure and dmabuf feedback, and
// the control state lists no layer surfaces. So it takes up to ringShots
// shots, one presented frame apart, instead of one.
func (d *testDesktop) awaitRing(t *testing.T, ctx context.Context, output string, rect domain.Rect) {
	t.Helper()
	x, y := max(rect.X-5, 1), rect.Y+rect.H/2
	var last string
	for range ringShots {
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
	t.Fatalf("no ring at %d,%d after %d shots: last pixel %s", x, y, ringShots, last)
}

func TestDesktopMoveHighlight(t *testing.T) {
	ctx := testContext(t)
	d := newDesktop(t, ctx)
	chat := aimocks.NewMockChat(t)
	a := d.agent(t, chat, nil)
	chat.EXPECT().Stream(mock.Anything, mock.Anything).Return(stream(
		call("1", "move_window", onWindow(d.b, `,"workspace":"current"`)),
		call("2", "highlight", onWindow(d.b, "")),
		call("3", "finish", `{"summary":"Moved and shown"}`),
		ai.Done{},
	), nil).Once()

	res, err := a.Submit(ctx, domain.ModeDesktop, "Move the second terminal here and show it")
	require.NoError(t, err)
	require.Equal(t, "Moved and shown", res.Summary)

	st := d.state(t, ctx)
	require.Len(t, st.Windows, 2)
	require.Equal(t, d.a, st.FocusedID(), "focus unchanged")
	b := window(t, st, d.b)
	output, current := st.Output, 0
	for _, o := range st.Outputs {
		if o.Name == output {
			current = o.Active
		}
	}
	require.Equal(t, current, b.Workspace, "window on the focused workspace")
	require.True(t, b.Visible)
	require.Equal(t, 1, window(t, st, d.a).Workspace)
	var rect domain.Rect
	for _, ws := range st.Workspaces {
		for _, col := range ws.Columns {
			for _, tile := range col.Windows {
				if tile.ID == d.b {
					rect = domain.Rect{X: int(tile.X), Y: int(tile.Y), W: int(tile.Width), H: int(tile.Height)}
				}
			}
		}
	}
	require.Positive(t, rect.W)
	d.awaitRing(t, ctx, output, rect)
}

func TestDesktopTakeover(t *testing.T) {
	ctx := testContext(t)
	d := newDesktop(t, ctx)
	chat := aimocks.NewMockChat(t)
	a := d.agent(t, chat, nil)
	ready, _ := scripted(chat,
		call("2", "toggle_fullscreen", onWindow(d.b, "")),
		call("1", "move_window", onWindow(d.b, `,"workspace":"current"`)))
	done := submit(t, ctx, a, "Move the second terminal here, then make it fullscreen")
	await(t, ctx, ready, done)

	// The user moves the mouse: a virtual pointer client is user input, not
	// control injection. Explicit environment: nothing leaks from ours.
	cmd := exec.CommandContext(ctx, d.bin, "pointer", "abs", "0.25", "0.5")
	cmd.Env = []string{
		"PATH=" + os.Getenv("PATH"),
		"XDG_RUNTIME_DIR=" + d.s.RuntimeDir,
		"WAYLAND_DISPLAY=" + filepath.Base(d.display),
	}
	out, err := cmd.CombinedOutput()
	require.NoError(t, err, "pointer client: %s", out)

	require.ErrorIs(t, result(t, ctx, done), domain.ErrUserTakeover)
	st := d.state(t, ctx)
	b := window(t, st, d.b)
	require.Equal(t, 1, b.Workspace, "the first action ran")
	require.False(t, b.Fullscreen, "the second action did not run")
}

func TestDesktopStaleTarget(t *testing.T) {
	ctx := testContext(t)
	d := newDesktop(t, ctx)
	chat := aimocks.NewMockChat(t)
	a := d.agent(t, chat, nil)
	ready, follow := scripted(chat, nil)
	done := submit(t, ctx, a, "Move the second terminal here")
	await(t, ctx, ready, done)

	// The window closes between the brief and the model's action.
	_, err := d.c.Do(ctx, "close-window", control.TargetWindow(d.b),
		control.WithUntil(control.Unmapped(d.b)), control.Timeout(10*time.Second))
	require.NoError(t, err)
	follow <- call("1", "move_window", onWindow(d.b, `,"workspace":"current"`))

	require.ErrorIs(t, result(t, ctx, done), domain.ErrStaleTarget)
	st := d.state(t, ctx)
	require.Len(t, st.Windows, 1)
	require.Equal(t, d.a, st.FocusedID())
}

// lockHandler records ext_session_lock_v1.locked.
type lockHandler struct {
	neferclient.NopHandler
	locked bool
}

func (h *lockHandler) Locked() { h.locked = true }

// lock locks the session the way a screen locker does and returns the
// unlock.
func (d *testDesktop) lock(t *testing.T, ctx context.Context) func() {
	t.Helper()
	c, err := neferclient.Connect(ctx, d.display)
	require.NoError(t, err)
	t.Cleanup(func() { _ = c.Close() })
	h := &lockHandler{}
	dispatchUntil := func(done func() bool) {
		for !done() {
			select {
			case <-c.Wake():
				require.NoError(t, c.Dispatch(h))
			case <-ctx.Done():
				t.Fatal(ctx.Err())
			}
		}
	}
	dispatchUntil(func() bool { return len(c.Outputs()) > 0 })
	l, err := c.Lock()
	require.NoError(t, err)
	for _, o := range c.Outputs() {
		s, err := l.NewSurface(o.Global)
		require.NoError(t, err)
		t.Cleanup(func() { _ = s.Close() })
	}
	dispatchUntil(func() bool { return h.locked })
	return func() {
		require.NoError(t, l.Unlock())
		require.NoError(t, c.Roundtrip())
	}
}

func TestDesktopLocked(t *testing.T) {
	ctx := testContext(t)
	d := newDesktop(t, ctx)
	chat := aimocks.NewMockChat(t)
	a := d.agent(t, chat, nil)
	ready, follow := scripted(chat, nil)
	done := submit(t, ctx, a, "Move the second terminal here")
	await(t, ctx, ready, done)

	// The screen locks while the model thinks. A test session is headless:
	// NeferWL suspends the state stream with a locked line on the desktop
	// only, so here the lock shows in the reply to the next action.
	unlock := d.lock(t, ctx)
	follow <- call("1", "move_window", onWindow(d.b, `,"workspace":"current"`))
	require.ErrorIs(t, result(t, ctx, done), domain.ErrDesktopLocked)
	unlock()
	require.Equal(t, 2, window(t, d.state(t, ctx), d.b).Workspace, "no action ran")
}

func TestDesktopConfirm(t *testing.T) {
	ctx := testContext(t)
	d := newDesktop(t, ctx)
	chat := aimocks.NewMockChat(t)
	confirm := portsmocks.NewMockConfirmer(t)
	confirm.EXPECT().Confirm(mock.Anything, "Close foot?").Return(false, nil).Once()
	a := d.agent(t, chat, confirm)
	chat.EXPECT().Stream(mock.Anything, mock.Anything).Return(stream(
		call("1", "close_window", onWindow(d.a, "")), ai.Done{},
	), nil).Once()
	chat.EXPECT().Stream(mock.Anything, mock.Anything).RunAndReturn(func(_ context.Context, r ai.ChatRequest) (<-chan ai.Event, error) {
		last := r.Messages[len(r.Messages)-1]
		for _, part := range last.Parts {
			if res, ok := part.(ai.ToolResult); ok && res.CallID == "1" {
				require.True(t, res.IsError)
				require.Equal(t, domain.ErrDeclined.Error(), res.Parts[0].(ai.Text).Text)
				return stream(call("2", "finish", `{"summary":"Kept it open"}`), ai.Done{}), nil
			}
		}
		t.Fatal("missing close_window result")
		return nil, nil
	}).Once()

	res, err := a.Submit(ctx, domain.ModeDesktop, "Close this terminal")
	require.NoError(t, err)
	require.Equal(t, "Kept it open", res.Summary)
	st := d.state(t, ctx)
	require.Len(t, st.Windows, 2)
	require.True(t, window(t, st, d.a).Visible, "window still mapped")
}

func TestDesktopCancel(t *testing.T) {
	ctx := testContext(t)
	d := newDesktop(t, ctx)
	chat := aimocks.NewMockChat(t)
	a := d.agent(t, chat, nil)
	ready, _ := scripted(chat, call("1", "move_window", onWindow(d.b, `,"workspace":"current"`)))
	runCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	done := submit(t, runCtx, a, "Move the second terminal here")
	await(t, ctx, ready, done)

	cancel() // nefervox cancel while the model is thinking
	require.ErrorIs(t, result(t, ctx, done), domain.ErrCanceled)
	require.Equal(t, 2, window(t, d.state(t, ctx), d.b).Workspace, "no action ran")
}
