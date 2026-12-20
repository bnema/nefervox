package gui

import (
	"testing"
	"time"

	"bnema.dev/nefergui"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestStackInputRects(t *testing.T) {
	for _, tc := range []struct {
		name           string
		top            bool
		olderY, newerY int32
	}{
		{"above pill", false, 32, 72},
		{"below pill", true, 48, 8},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := testRenderer(t)
			start := time.Now()
			m := newModel(tc.top)
			m.stack.add(bubbleMessage{text: "Older"}, start)
			m.stack.add(bubbleMessage{text: "Newer", kind: bubbleError}, start)
			m.layout = stackLayout{boxes: map[uint64]bubbleBox{1: {80, 32}, 2: {100, 32}}, icons: make(iconCache)}
			r.Resize(200, 112, 1)
			var out nefergui.Output
			ok, err := r.Render(&out, m, func(f *nefergui.Frame, m *model) { m.layout.view(f, m, start.Add(bubbleIn), 2) })
			require.NoError(t, err)
			require.True(t, ok)
			assert.Equal(t, []nefergui.Rect{{X: 60, Y: tc.olderY, Width: 80, Height: 32}, {X: 50, Y: tc.newerY, Width: 100, Height: 32}}, out.InputRects)
			for key := range m.layout.icons {
				assert.Equal(t, 32, key.size)
			}
			assert.True(t, r.HitWithin(100, float64(tc.newerY)+10, "bubble-2"))
		})
	}
}

func TestCardShrinkWrap(t *testing.T) {
	r := testRenderer(t)
	for _, tc := range []struct {
		name       string
		kind       bubbleKind
		text       string
		minH, maxH int32
	}{
		{"info", bubbleInfo, "Short text", 46, 53},
		{"confirm", bubbleConfirm, "Short text", 46, 53},
		{"error title", bubbleError, "Short text", 62, 70},
		{"wrap", bubbleConfirm, longSummary, 65, 115},
	} {
		t.Run(tc.name, func(t *testing.T) {
			box, err := measureCard(r, bubbleMessage{text: tc.text, kind: tc.kind})
			require.NoError(t, err)
			assert.GreaterOrEqual(t, box.h, tc.minH)
			assert.LessOrEqual(t, box.h, tc.maxH)
			assert.LessOrEqual(t, box.w, int32(bubbleMaxW))
			if tc.name != "wrap" {
				assert.Less(t, box.w, int32(200))
			}
		})
	}
}

func TestStackEntrance(t *testing.T) {
	for _, top := range []bool{false, true} {
		r := testRenderer(t)
		now := time.Now()
		m := newModel(top)
		m.stack.add(bubbleMessage{text: "New message"}, now)
		box, err := measureCard(r, m.stack.entries[0].message)
		require.NoError(t, err)
		m.layout = stackLayout{boxes: map[uint64]bubbleBox{1: box}, icons: make(iconCache)}
		r.Resize(int(box.w), int(box.h)+2*stackGap, 1)
		rectAt := func(elapsed time.Duration) nefergui.Rect {
			r.Invalidate()
			var out nefergui.Output
			_, err := r.Render(&out, m, func(f *nefergui.Frame, m *model) { m.layout.view(f, m, now.Add(elapsed), 1) })
			require.NoError(t, err)
			require.Len(t, out.InputRects, 1)
			return out.InputRects[0]
		}
		early, middle, end := rectAt(bubbleIn/10), rectAt(bubbleIn/2), rectAt(bubbleIn)
		if top {
			assert.Less(t, early.Y, middle.Y)
			assert.Less(t, middle.Y, end.Y)
		} else {
			assert.Greater(t, early.Y, middle.Y)
			assert.Greater(t, middle.Y, end.Y)
		}
		assert.Equal(t, int32(stackGap), end.Y)
		assert.Equal(t, box.h, end.Height)
	}
}
