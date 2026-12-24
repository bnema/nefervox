package desktop

import (
	"context"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"

	"bnema.dev/libnefer/control"
	"bnema.dev/nefervox/internal/domain"
)

// A compositor reports focus and workspaces through separate protocols, in no
// fixed order: a gesture includes the half that arrives second.
func TestDesktopGestureWaitsForLateChanges(t *testing.T) {
	showSecond := func(m *model) {
		m.Outputs[0].Workspaces[0].Active = false
		m.Outputs[0].Workspaces[1].Active = true
	}
	focusSecond := func(m *model) { m.Windows[0].Activated, m.Windows[1].Activated = false, true }
	for _, tt := range []struct {
		name        string
		action      domain.Action
		first, late func(*model)
	}{
		{"focus after workspace", domain.Action{Tool: domain.ToolFocusWorkspace, Workspace: 2}, showSecond, focusSecond},
		{"workspace after focus", domain.Action{Tool: domain.ToolFocusWindow, Window: 2}, focusSecond, showSecond},
	} {
		t.Run(tt.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				c, update := executorClient(t)
				x := newExecutor(c, nil, false, Options{}, false)
				defer func() { require.NoError(t, x.Close()) }()
				sent := make(chan struct{})
				request := func(mock.Arguments) { close(sent) }
				if tt.action.Tool == domain.ToolFocusWindow {
					c.EXPECT().Activate(mock.Anything, uint64(2)).Return(nil).Run(func(context.Context, uint64) { request(nil) }).Once()
				} else {
					c.EXPECT().ActivateWorkspace(mock.Anything, "DP-1", 2).Return(nil).Run(func(context.Context, string, int) { request(nil) }).Once()
				}
				go func() {
					<-sent
					update(tt.first)
					time.Sleep(5 * time.Millisecond) // virtual time
					update(tt.late)
				}()
				result, err := x.Run(t.Context(), tt.action)
				require.NoError(t, err)
				require.Contains(t, result.Text, "shows #2, focused 2")
				time.Sleep(time.Second)
				require.NoError(t, x.LossErr())
			})
		})
	}
}

// Focus and workspaces that keep changing, user input and cancellation all end
// the wait that follows a requested change.
func TestDesktopGestureInterruptedSettling(t *testing.T) {
	for _, tt := range []struct {
		name string
		// arrives is when the requested change shows.
		arrives time.Duration
		// then runs once it has.
		then    func(update func(func(*model)), input chan<- control.Event, cancel func(), done <-chan struct{})
		want    error
		elapsed time.Duration
		tripped bool
	}{
		{"never settles", 1500 * time.Millisecond, churn, domain.ErrActionUncertain, actionTimeout, false},
		{"user input", 0, func(_ func(func(*model)), input chan<- control.Event, _ func(), _ <-chan struct{}) {
			<-time.After(settleQuiet / 2)
			input <- control.Event{Kind: control.EventInput}
		}, domain.ErrUserTakeover, settleQuiet / 2, true},
		{"canceled", 0, func(_ func(func(*model)), _ chan<- control.Event, cancel func(), _ <-chan struct{}) {
			<-time.After(settleQuiet / 2)
			cancel()
		}, context.Canceled, settleQuiet / 2, false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				c, update := executorClient(t)
				f := newFeed()
				x := newExecutor(c, streamFrom(t, f), false, Options{}, false)
				synctest.Wait()
				defer func() { require.NoError(t, x.Close()) }()
				ctx, cancel := context.WithCancel(t.Context())
				defer cancel()
				done := make(chan struct{})
				sent := make(chan struct{})
				c.EXPECT().Activate(mock.Anything, uint64(2)).Return(nil).Run(func(context.Context, uint64) { close(sent) }).Once()
				var wg sync.WaitGroup
				wg.Go(func() {
					<-sent
					<-time.After(tt.arrives)
					update(func(m *model) { m.Windows[0].Activated, m.Windows[1].Activated = false, true })
					tt.then(update, f.events, cancel, done)
				})
				start := time.Now()
				_, err := x.Run(ctx, domain.Action{Tool: domain.ToolFocusWindow, Window: 2})
				elapsed := time.Since(start)
				close(done) // before any assertion, so that churn ends
				wg.Wait()
				require.Equal(t, tt.elapsed, elapsed)
				require.ErrorIs(t, err, tt.want)
				// The gesture's own focus change is not held against it.
				if tt.tripped {
					require.ErrorIs(t, x.guard.check(), tt.want)
				} else {
					require.NoError(t, x.guard.check())
				}
			})
		})
	}
}

// churn switches the shown workspace more often than settleQuiet until done.
func churn(update func(func(*model)), _ chan<- control.Event, _ func(), done <-chan struct{}) {
	tick := time.NewTicker(settleQuiet / 5)
	defer tick.Stop()
	for {
		select {
		case <-done:
			return
		case <-tick.C:
			update(func(m *model) {
				w := m.Outputs[0].Workspaces
				w[0].Active, w[1].Active = !w[0].Active, w[0].Active
			})
		}
	}
}
