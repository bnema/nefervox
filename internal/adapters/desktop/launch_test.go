package desktop

import (
	"context"
	"errors"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"bnema.dev/nefervox/internal/adapters/apps"
	"bnema.dev/nefervox/internal/domain"
	"github.com/stretchr/testify/require"
)

func TestRunLaunch(t *testing.T) {
	for _, tc := range []struct {
		name    string
		elapsed time.Duration
		wantErr error
	}{
		{"new focus", 2*time.Second + settleQuiet, nil},
		{"split focus events", 2*time.Second + settleQuiet, nil},
		{"workspace after focus", 2*time.Second + 5*time.Millisecond + settleQuiet, nil},
		{"never settles", launchTimeout, nil},
		{"focused just before the limit", launchTimeout, nil},
		{"no window", launchTimeout, nil},
		{"new window without focus", launchTimeout, nil},
		{"old window focused", time.Second, domain.ErrFocusChanged},
		{"competing window focused", time.Second, domain.ErrFocusChanged},
		{"canceled", time.Second, context.Canceled},
		{"spawn error", 0, domain.ErrActionFailed},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				const display = "/isolated/wayland"
				entry := apps.Entry{ID: "editor.desktop", Name: "Editor"}
				c, update := executorClient(t)
				x := newExecutor(c, nil, false, Options{Hands: "confirm", Display: display}, false)
				defer func() { require.NoError(t, x.Close()) }()
				sp := newAppSpawnerDouble(t)
				x.catalog[entry.ID], x.spawner = entry, sp
				x.hands = &hands{} // No display: the keyboard must reject before injection.
				x.looker = &outputLooker{previous: lastLook{output: "DP-1"}}
				x.guard.recordLook(focusOf(c.Snapshot()))
				ctx, cancel := context.WithCancel(context.Background())
				defer cancel()
				done := make(chan struct{})
				var wg sync.WaitGroup
				sp.EXPECT().Spawn(entry, display).RunAndReturn(func(apps.Entry, string) (int, error) {
					if tc.name == "spawn error" {
						return 0, errors.New("private exec detail")
					}
					if tc.name != "no window" {
						wg.Go(func() {
							time.Sleep(time.Second)
							switch tc.name {
							case "canceled":
								cancel()
							case "competing window focused":
								update(func(m *model) {
									m.Windows[0].Activated = false
									m.Windows = append(m.Windows, winInfo{ID: 3, AppID: "editor"}, winInfo{ID: 4, AppID: "other", Activated: true})
								})
							case "old window focused":
								update(func(m *model) { m.Windows[0].Activated = false; m.Windows[1].Activated = true })
							default:
								update(func(m *model) {
									m.Windows = append(m.Windows, winInfo{ID: 3, AppID: "editor", Outputs: []string{"DP-1"}})
									if tc.name == "split focus events" {
										m.Windows[0].Activated = false
									}
								})
								if tc.name != "new window without focus" {
									synctest.Wait()
									wait := time.Second
									if tc.name == "focused just before the limit" {
										wait = launchTimeout - time.Second - settleQuiet/2
									}
									<-time.After(wait)
									update(func(m *model) { m.Windows[0].Activated = false; m.Windows[2].Activated = true })
								}
								switch tc.name {
								case "workspace after focus":
									<-time.After(5 * time.Millisecond)
									update(func(m *model) {
										w := m.Outputs[0].Workspaces
										w[0].Active, w[1].Active = false, true
									})
								case "never settles":
									churn(update, nil, nil, done)
								}
							}
						})
					}
					return 123, nil
				}).Once()
				a := domain.Action{Tool: domain.ToolLaunch, App: entry.ID}
				_, err := x.Run(ctx, a)
				require.ErrorContains(t, err, "launch is not confirmed")
				_, need := x.Authorize(a)
				require.True(t, need)
				x.Granted(a)
				start := time.Now()
				got, err := x.Run(ctx, a)
				elapsed := time.Since(start)
				close(done) // before any assertion, so that churn ends
				wg.Wait()
				require.ErrorIs(t, err, tc.wantErr)
				require.Equal(t, tc.elapsed, elapsed)
				switch tc.name {
				case "workspace after focus":
					require.Contains(t, got.Text, "shows #2, focused 3")
				case "never settles", "focused just before the limit":
					require.Equal(t, "launched Editor; desktop still changing, look again", got.Text)
					require.False(t, got.IsError)
					require.NoError(t, x.guard.check(), "the launched window may keep focus")
				case "new focus", "split focus events":
					require.Contains(t, got.Text, "launched Editor")
					require.NoError(t, x.guard.check())
					update(func(m *model) { m.Windows[2].Activated = false; m.Windows[0].Activated = true })
					require.ErrorIs(t, x.guard.check(), domain.ErrFocusChanged)
				case "no window", "new window without focus":
					want := "launched Editor; no new window appeared, look again"
					if tc.name == "new window without focus" {
						want = "launched Editor; its window opened without focus, look again"
					}
					require.Equal(t, want, got.Text)
					require.False(t, got.IsError)
					_, err := x.Run(ctx, domain.Action{Tool: domain.ToolTypeText, Text: "hello"})
					require.ErrorContains(t, err, "call look first")
					require.ErrorIs(t, x.guard.beginGesture(true, true), domain.ErrKeyboardTargetUnverified)
					x.guard.recordLook(focusOf(c.Snapshot()))
					require.NoError(t, x.guard.beginGesture(true, true))
					x.guard.settleHand()
					require.NoError(t, x.guard.check())
				case "spawn error":
					require.NotContains(t, err.Error(), "private exec detail")
				}
				_, err = x.Run(ctx, a)
				require.ErrorContains(t, err, "launch is not confirmed")
			})
		})
	}
}
