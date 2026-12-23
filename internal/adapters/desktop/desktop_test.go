package desktop

import (
	"context"
	"errors"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"testing/synctest"

	"bnema.dev/libnefer/control"
	"bnema.dev/libnefer/control/controltest"
	"bnema.dev/libnefer/wayland"
	"bnema.dev/libnefer/wayland/capture"
	"bnema.dev/zerowrap"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"

	"bnema.dev/nefervox/internal/adapters/apps"
	"bnema.dev/nefervox/internal/domain"
	portsmocks "bnema.dev/nefervox/internal/mocks/ports"
)

func TestCheckDisplaySocket(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("XDG_RUNTIME_DIR", dir)
	socket := filepath.Join(dir, "test-display")
	listener, err := net.Listen("unix", socket)
	require.NoError(t, err)
	defer listener.Close()
	require.NoError(t, os.WriteFile(filepath.Join(dir, "regular"), nil, 0600))
	for _, tt := range []struct {
		display string
		ok      bool
	}{{"", false}, {"missing", false}, {"regular", false}, {socket, true}, {"test-display", true}} {
		t.Run(tt.display, func(t *testing.T) {
			err := (Executors{Opts: Options{Display: tt.display}}).Check()
			if tt.ok {
				require.NoError(t, err)
			} else {
				require.ErrorIs(t, err, domain.ErrDesktopUnavailable)
				require.ErrorContains(t, err, "no Wayland display")
			}
		})
	}
}

func desktopModel() model {
	return model{Windows: []winInfo{{ID: 1, AppID: "foot", Title: "Terminal", Outputs: []string{"DP-1"}, Activated: true}, {ID: 2, AppID: "web", Outputs: []string{"DP-1"}}}, Outputs: []outInfo{{Name: "DP-1", LogicalW: 100, LogicalH: 50, Workspaces: []wsInfo{{Name: "1", Number: 1, Active: true}, {Name: "web", Number: 2}}}}}
}

func executorClient(t *testing.T) (*desktopClientDouble, func(func(*model))) {
	t.Helper()
	c := newDesktopClientDouble(t)
	var mu sync.Mutex
	m := desktopModel()
	changed := make(chan struct{})
	lost := make(chan struct{})
	c.EXPECT().Changed().RunAndReturn(func() <-chan struct{} { mu.Lock(); defer mu.Unlock(); return changed })
	c.EXPECT().Snapshot().RunAndReturn(func() model { mu.Lock(); defer mu.Unlock(); return m.clone() })
	c.EXPECT().Lost().Return(lost)
	c.EXPECT().Shutdown().Return(nil).Once()
	return c, func(f func(*model)) {
		mu.Lock()
		defer mu.Unlock()
		before := focusedID(m)
		f(&m)
		if focusedID(m) != before {
			m.focusSeq++
		}
		close(changed)
		changed = make(chan struct{})
	}
}

func TestDesktopGestures(t *testing.T) {
	for _, tt := range []struct {
		name   string
		action domain.Action
		change func(*model)
		want   error
		text   string
	}{
		{"focus", domain.Action{Tool: domain.ToolFocusWindow, Window: 2}, func(m *model) { m.Windows[0].Activated = false; m.Windows[1].Activated = true }, nil, "focused 2"},
		{"fullscreen", domain.Action{Tool: domain.ToolToggleFullscreen, Window: 2}, func(m *model) { m.Windows[1].Fullscreen = true }, nil, "fullscreen"},
		{"close", domain.Action{Tool: domain.ToolCloseWindow, Window: 2}, func(m *model) { m.Windows = m.Windows[:1] }, nil, "window 2 closed"},
		{"workspace", domain.Action{Tool: domain.ToolFocusWorkspace, Workspace: 2}, func(m *model) { m.Outputs[0].Workspaces[0].Active = false; m.Outputs[0].Workspaces[1].Active = true }, nil, "shows #2"},
		{"current", domain.Action{Tool: domain.ToolFocusWorkspace, Workspace: -1}, nil, nil, "already shown"},
		{"fullscreen with unrelated focus", domain.Action{Tool: domain.ToolToggleFullscreen, Window: 2}, func(m *model) {
			m.Windows[1].Fullscreen = true
			m.Windows[0].Activated = false
			m.Windows[1].Activated = true
		}, domain.ErrFocusChanged, ""},
		{"close focused accepts next focus", domain.Action{Tool: domain.ToolCloseWindow, Window: 1}, func(m *model) { m.Windows = m.Windows[1:]; m.Windows[0].Activated = true }, nil, "window 1 closed; DP-1 shows #1, focused 2"},
		{"close unfocused keeps focus", domain.Action{Tool: domain.ToolCloseWindow, Window: 2}, func(m *model) { m.Windows = m.Windows[:1]; m.Windows[0].Activated = false }, domain.ErrFocusChanged, ""},
		{"focus with another window focused", domain.Action{Tool: domain.ToolFocusWindow, Window: 2}, func(m *model) {
			m.Windows[0].Activated = false
			m.Windows = append(m.Windows, winInfo{ID: 3, Outputs: []string{"DP-1"}, Activated: true})
		}, domain.ErrFocusChanged, ""},
		{"workspace accepts its focus", domain.Action{Tool: domain.ToolFocusWorkspace, Workspace: 2}, func(m *model) {
			m.Outputs[0].Workspaces[0].Active = false
			m.Outputs[0].Workspaces[1].Active = true
			m.Windows[0].Activated = false
			m.Windows[1].Activated = true
		}, nil, "shows #2, focused 2"},
		{"stale", domain.Action{Tool: domain.ToolCloseWindow, Window: 99}, nil, domain.ErrStaleTarget, ""},
		{"timeout", domain.Action{Tool: domain.ToolToggleFullscreen, Window: 2}, nil, domain.ErrActionUncertain, ""},
		{"takeover", domain.Action{Tool: domain.ToolCloseWindow, Window: 2}, nil, domain.ErrUserTakeover, ""},
		{"unsupported", domain.Action{Tool: domain.ToolTypeText}, nil, domain.ErrActionFailed, ""},
	} {
		t.Run(tt.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				c, update := executorClient(t)
				f := newFeed()
				x := newExecutor(c, streamFrom(t, f), false, Options{}, false)
				synctest.Wait()
				defer func() { require.NoError(t, x.Close()) }()
				ctx := t.Context()
				sent := make(chan struct{})
				getsRequest := tt.change != nil || tt.want == domain.ErrActionUncertain || tt.want == domain.ErrUserTakeover
				if getsRequest {
					var call *mock.Call
					switch tt.action.Tool {
					case domain.ToolFocusWindow:
						call = c.EXPECT().Activate(ctx, tt.action.Window).Return(nil).Call.Once()
					case domain.ToolToggleFullscreen:
						call = c.EXPECT().SetFullscreen(ctx, tt.action.Window, true).Return(nil).Call.Once()
					case domain.ToolCloseWindow:
						call = c.EXPECT().Close(ctx, tt.action.Window).Return(nil).Call.Once()
					case domain.ToolFocusWorkspace:
						call = c.EXPECT().ActivateWorkspace(ctx, "DP-1", 2).Return(nil).Call.Once()
					}
					call.Run(func(mock.Arguments) { close(sent) })
				}
				if tt.change != nil || tt.want == domain.ErrUserTakeover {
					go func() {
						<-sent
						if tt.change != nil {
							update(tt.change)
						} else {
							f.events <- control.Event{Kind: control.EventInput}
						}
					}()
				}
				result, err := x.Run(ctx, tt.action)
				require.ErrorIs(t, err, tt.want)
				if tt.want == nil {
					require.Contains(t, result.Text, tt.text)
					require.NoError(t, x.LossErr())
				}
			})
		})
	}
}

func TestDesktopLookAndHighlight(t *testing.T) {
	c, _ := executorClient(t)
	cap := newOutputCaptureDouble(t)
	hl := portsmocks.NewMockHighlighter(t)
	ctx := t.Context()
	clear := hl.EXPECT().Clear().Return(errors.New("old highlight already gone")).Once()
	outputs := cap.EXPECT().Outputs(ctx).Return([]wayland.Output{{Name: "DP-1", LogicalWidth: 100, LogicalHeight: 50}}, nil).Once()
	mock.InOrder(clear, outputs)
	cap.EXPECT().Capture(ctx, "DP-1", mock.Anything).Run(func(_ context.Context, _ string, f *capture.Frame) { f.Resize(200, 100, 800, formatXRGB8888) }).Return(nil).Once()
	hl.EXPECT().Show(ctx, domain.Highlight{Output: "DP-1", OutputW: 100, OutputH: 50, Rect: domain.Rect{X: 10, Y: 5, W: 20, H: 15}, Label: "target"}).Return(nil).Once()
	hl.EXPECT().Clear().Return(nil).Once()
	x := newExecutor(c, nil, false, Options{Capture: cap, Highlighter: hl}, true)
	defer func() { require.NoError(t, x.Close()) }()
	require.True(t, x.Vision())
	require.Equal(t, "Close foot?", x.Prompt(domain.Action{Window: 1}))
	a := domain.Action{Tool: domain.ToolHighlight, Area: &domain.Rect{X: 20, Y: 10, W: 40, H: 30}, Label: "target"}
	_, err := x.Run(ctx, a)
	require.ErrorIs(t, err, domain.ErrActionFailed)
	got, err := x.Run(ctx, domain.Action{Tool: domain.ToolLook})
	require.NoError(t, err)
	require.NotEmpty(t, got.Image)
	_, err = x.Run(ctx, a)
	require.NoError(t, err)
	// Focus on another screen: the look no longer shows it. Run would stop
	// on the focus change first, so check highlight's own test directly.
	m := desktopModel()
	m.Outputs = append(m.Outputs, outInfo{Name: "DP-2", LogicalW: 100, LogicalH: 50})
	m.Windows[0].Activated, m.Windows[1].Activated = false, true
	m.Windows[1].Outputs = []string{"DP-2"}
	_, err = x.highlight(ctx, a, m)
	require.ErrorIs(t, err, domain.ErrActionFailed)
	require.ErrorContains(t, err, "call look")
}

func TestDesktopBrief(t *testing.T) {
	m := desktopModel()
	m.Windows[0].Title = "Ter\nnal\u202e"
	m.Windows[0].Fullscreen = true
	require.Equal(t, `Desktop state.
takeover detection is limited to focus changes
Screens:
- DP-1, focused: workspaces 1 (active), web(2)
Windows (id, app, title, screen, state):
- 1 "foot" "Ternal", DP-1, focused, fullscreen
- 2 "web" "", DP-1
`, brief(m, limitedTakeover))
	for range 100 {
		m.Windows = append(m.Windows, winInfo{Title: strings.Repeat("界", 80)})
	}
	got := brief(m, "")
	require.LessOrEqual(t, len(got), maxBriefBytes)
	require.Regexp(t, `\+\d+ more windows\n$`, got)
}

func TestNeferWLTagsVirtualInput(t *testing.T) {
	for _, tt := range []struct {
		name   string
		events []string
		want   bool
	}{
		{name: "advertised", events: []string{"state", "input", "input-virtual"}, want: true},
		{name: "plain input only", events: []string{"state", "input"}},
		{name: "older server", events: nil},
	} {
		t.Run(tt.name, func(t *testing.T) {
			srv := controltest.NewServer(t, "nvx-hello")
			srv.Handle(control.OpHello, func(control.Request) control.Reply {
				return control.Reply{OK: true, V: 1, Caps: []string{"read"}, Events: tt.events}
			})
			o := NeferWLOptions{SessionID: "nvx-hello", RuntimeDir: srv.RuntimeDir()}
			got, err := o.tagsVirtualInput(t.Context())
			require.NoError(t, err)
			require.Equal(t, tt.want, got)
			// The connection is only used for the hello.
			for _, r := range srv.Requests() {
				require.Equal(t, control.OpHello, r.Op)
			}
		})
	}
	t.Run("no server", func(t *testing.T) {
		o := NeferWLOptions{SessionID: "nvx-none", RuntimeDir: t.TempDir()}
		_, err := o.tagsVirtualInput(t.Context())
		require.Error(t, err)
	})
}

// Open needs the server's hello to pick the takeover rule once it follows
// the input stream: a failed hello fails Open and releases everything.
func TestAttachReadsNeferWLCapabilities(t *testing.T) {
	const stream = "# connect\n{\"id\":1,\"ok\":true}\n{\"event\":\"state\",\"rev\":1,\"reset\":true,\"state\":{\"output\":\"DP-1\"}}\n# hold\n"
	for _, tt := range []struct {
		name   string
		hello  func(control.Request) control.Reply
		tagged bool
		fail   bool
	}{
		{name: "tagging advertised", tagged: true, hello: func(control.Request) control.Reply {
			return control.Reply{OK: true, V: 1, Events: []string{"state", "input", "input-virtual"}}
		}},
		{name: "older server", hello: func(control.Request) control.Reply {
			return control.Reply{OK: true, V: 1}
		}},
		{name: "hello refused", fail: true, hello: func(control.Request) control.Reply {
			return control.Reply{ErrorCode: "forbidden"}
		}},
		{name: "incompatible hello", fail: true, hello: func(control.Request) control.Reply {
			return control.Reply{OK: true, V: 99}
		}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			script := filepath.Join(t.TempDir(), "stream.jsonl")
			require.NoError(t, os.WriteFile(script, []byte(stream), 0o600))
			srv := controltest.NewServer(t, "nvx-attach")
			srv.ReplayStream(script)
			srv.Handle(control.OpHello, tt.hello)
			var c desktopClient
			if tt.fail {
				// No executor is built: only the shutdown is expected.
				bare := newDesktopClientDouble(t)
				bare.EXPECT().Shutdown().Return(nil).Once()
				c = bare
			} else {
				c, _ = executorClient(t)
			}
			e := Executors{Opts: Options{NeferWL: NeferWLOptions{SessionID: "nvx-attach", RuntimeDir: srv.RuntimeDir()}}}
			x, err := e.attach(t.Context(), c, zerowrap.Logger{}, false)
			if tt.fail {
				require.ErrorIs(t, err, domain.ErrDesktopUnavailable)
				require.ErrorContains(t, err, "cannot read NeferWL control capabilities")
				require.Nil(t, x)
				return
			}
			require.NoError(t, err)
			ex := x.(*executor)
			require.Equal(t, tt.tagged, ex.guard.tagged)
			require.NotNil(t, ex.guard.src)
			require.NoError(t, x.Close())
		})
	}
}

func TestExecutorLaunchBrief(t *testing.T) {
	for _, mode := range []string{"off", "confirm", "yolo"} {
		t.Run(mode, func(t *testing.T) {
			root := t.TempDir()
			require.NoError(t, os.WriteFile(filepath.Join(root, "never-started"), nil, 0700))
			dir := filepath.Join(root, "applications")
			require.NoError(t, os.Mkdir(dir, 0700))
			for _, row := range []struct{ id, name string }{{"z.desktop", "Alpha"}, {"a.desktop", "Zulu"}} {
				require.NoError(t, os.WriteFile(filepath.Join(dir, row.id), []byte("[Desktop Entry]\nType=Application\nName="+row.name+"\nExec=never-started\n"), 0600))
			}
			c, _ := executorClient(t)
			x := newExecutor(c, nil, false, Options{Hands: mode, Apps: apps.Options{DataDirs: []string{root}, Path: root}}, false)
			t.Cleanup(func() { require.NoError(t, x.Close()) })
			if mode == "off" {
				require.NotContains(t, x.Brief(), "Apps you can launch:")
			} else {
				require.True(t, strings.HasSuffix(x.Brief(), "Apps you can launch:\nz.desktop: Alpha\na.desktop: Zulu\n"))
			}
			require.Equal(t, mode != "off", x.HasApp("a.desktop"))
			require.False(t, x.HasApp("missing.desktop"))
		})
	}
}
