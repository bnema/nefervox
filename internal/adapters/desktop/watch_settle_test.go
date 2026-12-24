package desktop

import (
	"testing"

	"bnema.dev/zerowrap"
	"github.com/stretchr/testify/require"

	"bnema.dev/nefervox/internal/domain"
)

// The model a gesture ends on may not have been checked yet: settle holds it to
// the gesture's restriction, and accepts the focus the gesture itself caused.
func TestGuardSettleChecksGestureFocus(t *testing.T) {
	focused := func(id uint64) model {
		return model{focusSeq: id, Windows: []winInfo{{ID: id, Activated: true}}}
	}
	for _, tt := range []struct {
		name  string
		final uint64
		want  error
	}{
		{"the gesture's own window", 2, nil},
		{"another window", 3, domain.ErrFocusChanged},
	} {
		t.Run(tt.name, func(t *testing.T) {
			view := newViewDouble(t)
			current := focused(1)
			view.EXPECT().Changed().Return(make(chan struct{}))
			view.EXPECT().Lost().Return(make(chan struct{}))
			view.EXPECT().Snapshot().RunAndReturn(func() model { return current })
			g := startWatchGuard(view, nil, false, zerowrap.Logger{})
			defer func() { require.NoError(t, g.close()) }()
			require.NoError(t, g.begin(false))
			require.NoError(t, g.restrictGestureFocus(func(m model) bool { return focusedID(m) != 3 }))
			current = focused(tt.final) // no change notification
			g.settle(tt.final)          // the caller expects what it last saw
			require.ErrorIs(t, g.check(), tt.want)
		})
	}
}
