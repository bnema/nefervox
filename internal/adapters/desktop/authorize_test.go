package desktop

import (
	"testing"
	"testing/synctest"

	"bnema.dev/nefervox/internal/adapters/apps"
	"bnema.dev/nefervox/internal/domain"
	"github.com/stretchr/testify/require"
)

func TestDesktopHandPolicy(t *testing.T) {
	for _, tt := range []struct {
		mode           string
		ask, advertise bool
	}{{"", true, true}, {"confirm", true, true}, {"off", false, false}, {"yolo", false, true}} {
		t.Run(tt.mode, func(t *testing.T) {
			c, update := executorClient(t)
			opts := Options{Hands: tt.mode}
			x := newExecutor(c, nil, false, opts, false)
			t.Cleanup(func() { require.NoError(t, x.Close()) })
			x.looker = &outputLooker{previous: lastLook{output: "DP-1"}}
			a := domain.Action{Tool: domain.ToolClick}
			prompt, need := x.Authorize(a)
			require.Equal(t, tt.ask, need)
			if need {
				require.Equal(t, `Let the agent click and type on screen DP-1 (focused: "foot")?`, prompt)
			}
			x.Granted(a)
			text := domain.Action{Tool: domain.ToolTypeText, Text: "hello"}
			_, need = x.Authorize(text)
			require.False(t, need)
			update(func(m *model) {
				m.Windows[0].Activated = false
				m.Windows[1].Activated = true
				m.Windows[1].AppID = "\n"
				m.Windows[1].Outputs = []string{"DP-2"}
			})
			x.looker.previous.output = "DP-2"
			prompt, need = x.Authorize(text)
			require.Equal(t, tt.ask, need)
			if need {
				require.Equal(t, `Let the agent click and type on screen DP-2 (focused: "window 2")?`, prompt)
			}
			_, need = x.Authorize(domain.Action{Tool: domain.ToolCloseWindow})
			require.False(t, need)
			tools := (Executors{Opts: opts}).Tools()
			for _, vision := range []bool{false, true} {
				count := 0
				for _, spec := range tools.Specs(vision) {
					if domain.IsHand(spec.Name) {
						count++
					}
				}
				if vision && tt.advertise {
					require.Equal(t, 4, count)
				} else {
					require.Zero(t, count)
				}
			}
			if tt.mode == "off" {
				// Use a fresh executor so the simulated change above cannot trip the guard.
				c, _ := executorClient(t)
				off := newExecutor(c, nil, false, opts, false)
				t.Cleanup(func() { require.NoError(t, off.Close()) })
				_, err := off.Run(t.Context(), a)
				require.ErrorIs(t, err, domain.ErrActionFailed)
				require.ErrorContains(t, err, "hands are disabled")
			}
		})
	}
}

func TestHandTargetChanges(t *testing.T) {
	for _, tt := range []struct {
		name                     string
		beforeApproval, noWindow bool
		sameScreen               bool
	}{
		{name: "focus changes before approval", beforeApproval: true},
		{name: "screen changes after approval"},
		{name: "same screen focus changes after approval", sameScreen: true},
		{name: "keyboard needs a focused window", noWindow: true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			c, update := executorClient(t)
			x := newExecutor(c, nil, false, Options{Hands: "confirm"}, false)
			t.Cleanup(func() { require.NoError(t, x.Close()) })
			x.looker = &outputLooker{previous: lastLook{output: "DP-1"}}
			a := domain.Action{Tool: domain.ToolTypeText, Text: "hello"}
			_, need := x.Authorize(a)
			require.True(t, need)
			if !tt.beforeApproval {
				x.Granted(a)
			}
			require.NoError(t, x.guard.begin(true))
			update(func(m *model) {
				m.Windows[0].Activated = false
				if !tt.noWindow {
					m.Windows[1].Activated = true
				}
				if !tt.beforeApproval && !tt.noWindow && !tt.sameScreen {
					m.Windows[1].Outputs = []string{"DP-2"}
				}
			})
			x.guard.settleHand()
			if tt.beforeApproval {
				x.Granted(a)
			}
			err := x.checkHand("DP-1", true)
			if tt.sameScreen {
				require.NoError(t, err)
				_, need = x.Authorize(a)
				require.False(t, need)
				return
			}
			require.ErrorIs(t, err, domain.ErrActionFailed)
			if tt.noWindow {
				require.ErrorContains(t, err, "no focused window")
				return
			}
			if !tt.beforeApproval {
				x.looker.previous.output = "DP-2"
			}
			_, need = x.Authorize(a)
			require.True(t, need)
		})
	}
}

func TestHandRunRevalidates(t *testing.T) {
	for _, tt := range []struct {
		name   string
		change func(*model)
		look   string
		want   string
	}{
		{name: "focus moves to another screen", change: func(m *model) {
			m.Windows[0].Activated, m.Windows[1].Activated = false, true
			m.Windows[1].Outputs = []string{"DP-2"}
		}, look: "DP-1", want: "call look first"},
		{name: "look on an unapproved screen", change: func(m *model) {
			m.Windows[0].Activated, m.Windows[1].Activated = false, true
			m.Windows[1].Outputs = []string{"DP-2"}
		}, look: "DP-2", want: "not confirmed"},
		{name: "no focused window for keys", change: func(m *model) { m.Windows[0].Activated = false }, look: "DP-1", want: "no focused window"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				c, update := executorClient(t)
				x := newExecutor(c, nil, false, Options{Hands: "confirm"}, false)
				defer func() { require.NoError(t, x.Close()) }()
				// No display: an injection that passed validation could not connect anywhere.
				x.hands = &hands{}
				x.looker = &outputLooker{previous: lastLook{output: "DP-1", imageW: 100, imageH: 50}}
				a := domain.Action{Tool: domain.ToolTypeText, Text: "hello"}
				_, need := x.Authorize(a)
				require.True(t, need)
				x.Granted(a)
				// A previous hand gesture may move focus during its settle window.
				require.NoError(t, x.guard.begin(true))
				update(tt.change)
				x.guard.settleHand()
				x.looker.previous.output = tt.look
				_, err := x.Run(t.Context(), a)
				require.ErrorIs(t, err, domain.ErrActionFailed)
				require.ErrorContains(t, err, tt.want)
			})
		})
	}
}

func TestUnresolvedFocusedOutput(t *testing.T) {
	for _, tool := range []domain.ToolName{domain.ToolTypeText, domain.ToolClick} {
		t.Run(string(tool), func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				c, update := executorClient(t)
				x := newExecutor(c, nil, false, Options{Hands: "yolo"}, false)
				defer func() { require.NoError(t, x.Close()) }()
				x.hands = &hands{}
				x.looker = &outputLooker{previous: lastLook{output: "DP-1", imageW: 100, imageH: 50}}
				x.guard.recordLook(focusOf(c.Snapshot()))
				update(func(m *model) { m.Windows[0].Outputs = nil })
				_, err := x.Run(t.Context(), domain.Action{Tool: tool, Button: "left", Count: 1})
				require.ErrorIs(t, err, domain.ErrActionFailed)
				require.ErrorContains(t, err, "cannot tell which screen has focus; look again")
				require.NoError(t, x.LossErr())
			})
		})
	}
}

func TestKeyboardTargetPinning(t *testing.T) {
	for _, tt := range []struct {
		name          string
		click         []uint64
		late, during  uint64
		afterKeyboard bool
		want          error
	}{
		{name: "after look"},
		{name: "one click transition", click: []uint64{2}, want: domain.ErrKeyboardTargetUnverified},
		{name: "click returns to look window", click: []uint64{2, 1}, want: domain.ErrKeyboardTargetUnverified},
		{name: "steal during click grace", click: []uint64{}, late: 2, want: domain.ErrKeyboardTargetUnverified},
		{name: "click bounce", click: []uint64{2, 1, 2}, want: domain.ErrKeyboardTargetUnverified},
		{name: "steal during typing", during: 2},
		{name: "focus not forgiven during keyboard input grace", during: 2, afterKeyboard: true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				c, update := executorClient(t)
				x := newExecutor(c, nil, true, Options{Hands: "yolo"}, false)
				defer func() { require.NoError(t, x.Close()) }()
				x.guard.recordLook(focusOf(c.Snapshot()))
				set := func(id uint64) {
					update(func(m *model) {
						for i := range m.Windows {
							m.Windows[i].Activated = m.Windows[i].ID == id
						}
					})
				}
				if tt.click != nil {
					require.NoError(t, x.guard.begin(true))
					for _, id := range tt.click {
						set(id)
					}
					x.guard.settleHand()
				}
				if tt.late != 0 {
					set(tt.late)
				}
				err := x.guard.beginGesture(true, true)
				require.ErrorIs(t, err, tt.want)
				require.NoError(t, x.LossErr())
				if tt.want != nil {
					x.guard.recordLook(focusOf(c.Snapshot()))
					require.NoError(t, x.guard.beginGesture(true, true))
				}
				if tt.afterKeyboard {
					x.guard.settleHand()
				}
				if tt.during != 0 {
					set(tt.during)
					requireWatchLoss(t, x.guard, domain.ErrFocusChanged)
				}
			})
		})
	}
}

func TestLaunchConsent(t *testing.T) {
	const id = "editor.desktop"
	launch := domain.Action{Tool: domain.ToolLaunch, App: id}
	other := domain.Action{Tool: domain.ToolLaunch, App: "other.desktop"}
	hand := domain.Action{Tool: domain.ToolClick}
	for _, tc := range []struct {
		mode         string
		ask, allowed bool
	}{
		{"confirm", true, true}, {"", true, true}, {"yolo", false, true}, {"off", false, false},
	} {
		t.Run(tc.mode, func(t *testing.T) {
			c, _ := executorClient(t)
			x := newExecutor(c, nil, false, Options{Hands: tc.mode}, false)
			t.Cleanup(func() { require.NoError(t, x.Close()) })
			x.catalog = map[string]apps.Entry{id: {ID: id, Name: "Text Editor"}, other.App: {ID: other.App, Name: "Other"}}
			x.looker = &outputLooker{previous: lastLook{output: "DP-1"}}
			ask := func() {
				prompt, need := x.Authorize(launch)
				require.Equal(t, tc.ask, need)
				if need {
					require.Equal(t, "Let the agent open Text Editor (editor.desktop)?", prompt)
				} else {
					require.Empty(t, prompt)
				}
			}
			if tc.ask {
				_, need := x.Authorize(hand)
				require.True(t, need)
				x.Granted(hand)
				ask()
				x.Granted(other)
				require.ErrorIs(t, x.takeLaunchGrant(id), domain.ErrActionFailed)
				ask()
				x.Granted(launch)
				require.ErrorIs(t, x.takeLaunchGrant(other.App), domain.ErrActionFailed)
				require.ErrorIs(t, x.takeLaunchGrant(id), domain.ErrActionFailed)
			}
			for range 2 {
				ask()
				if tc.ask {
					x.Granted(launch)
				}
				if tc.allowed {
					require.NoError(t, x.takeLaunchGrant(id))
				} else {
					require.ErrorIs(t, x.takeLaunchGrant(id), domain.ErrActionFailed)
				}
				if tc.ask {
					require.ErrorIs(t, x.takeLaunchGrant(id), domain.ErrActionFailed)
				}
			}
			_, need := x.Authorize(hand)
			require.False(t, need)
		})
	}
}
