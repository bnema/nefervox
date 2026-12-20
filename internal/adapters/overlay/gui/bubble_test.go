package gui

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"bnema.dev/nefergui"
	"bnema.dev/nefergui/neferguitest"

	"bnema.dev/nefervox/internal/domain"
)

// longSummary is a real agent summary, longer than the pill ever showed.
const longSummary = "J'ai amené Firefox ici et je l'ai mis au premier plan. Je n'ai pas pu afficher " +
	"les téléchargements récents, car cela demande un clic ou un raccourci clavier et je ne peux ni " +
	"cliquer ni taper."

func testRenderer(t *testing.T) *nefergui.Renderer {
	t.Helper()
	r, err := neferguitest.NewRenderer(nefergui.RendererConfig{})
	require.NoError(t, err)
	t.Cleanup(func() { _ = r.Close() })
	return r
}

// span is the extent of keyed element key along a line of the last
// committed layout: x from 0 to w at height y, or y from 0 to h at x.
func span(r *nefergui.Renderer, key string, n int, at func(i int) (x, y float64)) (lo, hi int, ok bool) {
	lo, hi = -1, -1
	for i := range n {
		if x, y := at(i); r.HitWithin(x, y, key) {
			if lo < 0 {
				lo = i
			}
			hi = i
		}
	}
	return lo, hi, lo >= 0
}

func renderAt(t *testing.T, r *nefergui.Renderer, w, h int, m *model, v func(*nefergui.Frame, *model)) {
	t.Helper()
	r.Resize(w, h, 1)
	r.Invalidate() // a new model at the same size still rebuilds
	var out nefergui.Output
	ok, err := r.Render(&out, m, v)
	require.NoError(t, err)
	require.True(t, ok)
}

// pillWidth is the width of the pill drawn for v.
func pillWidth(t *testing.T, v domain.View) int {
	t.Helper()
	r := testRenderer(t)
	m := newModel(false)
	m.set(v, time.Now())
	renderAt(t, r, surfaceW, surfaceH, m, viewNow)
	l, rr, ok := span(r, "pill", surfaceW, func(i int) (float64, float64) { return float64(i) + 0.5, surfaceH / 2 })
	require.True(t, ok)
	return rr - l + 1
}

func TestPillDoesNotShowMessage(t *testing.T) {
	for _, tc := range messagePhases {
		t.Run(tc.name, func(t *testing.T) {
			v := domain.View{Phase: tc.phase, Started: time.Now()}
			bare := pillWidth(t, v)
			v.Message = longSummary
			assert.Equal(t, bare, pillWidth(t, v))
		})
	}
}

func TestBubbleLayer(t *testing.T) {
	bottom := bubbleLayer(false, 300, 90)
	assert.Equal(t, "nefervox-bubble", bottom.Namespace)
	assert.Equal(t, [2]int32{300, 90}, [2]int32{bottom.Width, bottom.Height})
	assert.Equal(t, layer(false).Anchors, bottom.Anchors)
	assert.Equal(t, [4]int32{0, 0, pillEdge, 0}, bottom.Margin)
	assert.NotNil(t, bottom.InputRects)
	assert.Empty(t, bottom.InputRects, "click-through")

	top := bubbleLayer(true, 300, 90)
	assert.Equal(t, layer(true).Anchors, top.Anchors)
	assert.Equal(t, [4]int32{pillEdge, 0, 0, 0}, top.Margin)
}

// pillEdge is the far side of the pill drawn in its surface.
func TestPillEdge(t *testing.T) {
	r := testRenderer(t)
	m := newModel(false)
	m.set(domain.View{Phase: domain.PhaseDone}, time.Now())
	renderAt(t, r, surfaceW, surfaceH, m, viewNow)
	lo, hi, ok := span(r, "pill", surfaceH, func(i int) (float64, float64) { return surfaceW / 2, float64(i) + 0.5 })
	require.True(t, ok)
	assert.Equal(t, pillH, hi-lo+1)
	// Bottom anchoring: the surface's bottom is margin above the edge.
	assert.Equal(t, pillEdge, margin+surfaceH-lo)
}
