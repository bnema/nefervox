package gui

import (
	"strings"
	"testing"
	"time"

	"bnema.dev/neferclient"
	"bnema.dev/nefergui"
	"bnema.dev/zerowrap"
	"github.com/stretchr/testify/require"

	"bnema.dev/nefervox/internal/domain"
	clipboardmocks "bnema.dev/nefervox/internal/mocks/overlayclipboard"
)

func TestReportCaps(t *testing.T) {
	for _, tc := range []struct {
		name    string
		outputs []neferclient.Output
		want    bubbleBox
	}{
		{"single", []neferclient.Output{{LogicalWidth: 1024, LogicalHeight: 640}}, bubbleBox{460, 384}},
		{"mixed HiDPI and unknown", []neferclient.Output{{LogicalWidth: 1200, LogicalHeight: 900, Scale: 2}, {LogicalWidth: 1920, LogicalHeight: 800}, {LogicalWidth: 1}}, bubbleBox{540, 480}},
		{"fallback", nil, bubbleBox{576, 432}},
		{"720 cap", []neferclient.Output{{LogicalWidth: 1920, LogicalHeight: 1080}}, bubbleBox{720, 648}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w, h := reportCaps(tc.outputs)
			require.Equal(t, tc.want, bubbleBox{w, h})
		})
	}
}

func TestReportPersistsCopiesAndCloses(t *testing.T) {
	m := newModel(true)
	now := time.Now()
	full := strings.Repeat("A line of report text.\n\n", 150)
	m.set(domain.View{Phase: domain.PhaseDone, Report: true, Message: full}, now)
	id := m.stack.reportID()
	require.NotZero(t, id)
	require.Equal(t, full, m.stack.entries[0].message.text)
	require.Len(t, m.stack.entries[0].blocks, 2*150-1, "lines with one gap between paragraphs")
	now = now.Add(time.Hour)
	m.stack.expire(now)
	require.Equal(t, id, m.stack.reportID())
	b := bubble{m: m, s: &hosted{}}
	require.True(t, b.reporting())
	require.False(t, b.drained(false))

	r := testRenderer(t)
	box := bubbleBox{460, 384}
	m.layout = stackLayout{boxes: map[uint64]bubbleBox{id: box}, icons: make(iconCache)}
	r.Resize(int(box.w), int(box.h)+2*stackGap, 1)
	var out nefergui.Output
	_, err := r.Render(&out, m, func(f *nefergui.Frame, m *model) { m.layout.view(f, m, now, 1) })
	require.NoError(t, err)
	require.Equal(t, []nefergui.Rect{{Y: stackGap, Width: box.w, Height: box.h}}, out.InputRects)
	require.True(t, r.Input(&nefergui.Input{Kind: nefergui.InputPointerAxis, X: 30, Y: 55, DY: 40, Source: nefergui.AxisSourceFinger}), "report body accepts scrolling")
	clipboard := clipboardmocks.NewMockClipboard(t)
	clipboard.EXPECT().SetClipboardText([]byte(full)).Return(nil).Once()
	require.True(t, m.stack.copy(id, clipboard, now, zerowrap.Logger{}))
	require.False(t, dismissReportAt(&m.stack, r, 30, 55, now))
	// Close is the rightmost 16px icon, inside the card's padding and border.
	require.True(t, dismissReportAt(&m.stack, r, float64(box.w)-26, stackGap+23, now))
	require.False(t, b.reporting())
	require.True(t, b.drained(true))
}
