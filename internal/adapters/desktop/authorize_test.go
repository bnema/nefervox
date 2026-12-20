package desktop

import (
	"testing"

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
			x := newExecutor(c, nil, opts, false)
			t.Cleanup(func() { require.NoError(t, x.Close()) })
			a := domain.Action{Tool: domain.ToolClick}
			prompt, need := x.Authorize(a)
			require.Equal(t, tt.ask, need)
			if need {
				require.Equal(t, `Let the agent click and type in "foot"?`, prompt)
			}
			x.Granted(a)
			text := domain.Action{Tool: domain.ToolTypeText, Text: "hello"}
			_, need = x.Authorize(text)
			require.False(t, need)
			update(func(m *model) {
				m.Windows[0].Activated = false
				m.Windows[1].Activated = true
				m.Windows[1].AppID = "\n"
			})
			prompt, need = x.Authorize(text)
			require.Equal(t, tt.ask, need)
			if need {
				require.Equal(t, `Let the agent click and type in "window 2"?`, prompt)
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
				off := newExecutor(c, nil, opts, false)
				t.Cleanup(func() { require.NoError(t, off.Close()) })
				_, err := off.Run(t.Context(), a)
				require.ErrorIs(t, err, domain.ErrActionFailed)
				require.ErrorContains(t, err, "hands are disabled")
			}
		})
	}
}
