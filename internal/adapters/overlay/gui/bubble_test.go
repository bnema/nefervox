package gui

import (
	"strings"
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

func doneModel(top bool, msg string) *model {
	m := newModel(top)
	m.set(domain.View{Phase: domain.PhaseDone, Message: msg}, time.Now())
	return m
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

func bubbleNow(f *nefergui.Frame, m *model) { bubbleView(f, m, time.Now(), true) }

func TestBubbleSizeFitsText(t *testing.T) {
	r := testRenderer(t)
	sw, sh, err := bubbleSize(r, doneModel(false, "Done."))
	require.NoError(t, err)
	lw, lh, err := bubbleSize(r, doneModel(false, longSummary))
	require.NoError(t, err)
	vw, vh, err := bubbleSize(r, doneModel(false, longSummary+" "+longSummary+" "+longSummary))
	require.NoError(t, err)

	assert.Less(t, sw, int32(200), "short text shrink-wraps")
	assert.Equal(t, int32(bubbleMaxW), lw, "long text wraps at the widest bubble")
	assert.Equal(t, int32(bubbleMaxW), vw)
	// One line is about 21px: the long summary takes several lines, and
	// three of them take about three times the lines.
	assert.GreaterOrEqual(t, lh-sh, int32(2*21), "long text is taller")
	assert.Greater(t, vh-lh, 2*(lh-sh), "height follows the text")

	// Line breaks of the summary are kept: two short lines are taller than one.
	_, two, err := bubbleSize(r, doneModel(false, "Done.\nAll good."))
	require.NoError(t, err)
	assert.GreaterOrEqual(t, two-sh, int32(18))
}

// The longest summary, in wide Latin, CJK or emoji, fits a surface of a
// reasonable height that holds every line: nothing is capped or clipped.
func TestBubbleSizeMaxSummary(t *testing.T) {
	r := testRenderer(t)
	const most = domain.MaxSummaryRunes
	for _, msg := range []string{strings.Repeat("W", most), strings.Repeat("Wé ", most/3),
		strings.Repeat("漢", most), strings.Repeat("😀", most)} {
		m := doneModel(false, msg)
		w, h, err := bubbleSize(r, m)
		require.NoError(t, err)
		assert.LessOrEqual(t, w, int32(bubbleMaxW))
		assert.Less(t, h, int32(400), "a few lines")
		m.bubbleAt = time.Now().Add(-time.Second)
		renderAt(t, r, int(w), int(h), m, bubbleNow)
		_, end, ok := span(r, "bubble", int(h), func(i int) (float64, float64) { return float64(w) / 2, float64(i) + 0.5 })
		require.True(t, ok)
		assert.Equal(t, int(h)-1-bubbleSlide-tailH, end, "the bubble ends at its tail, inside the surface")
	}
}

// Without the pill's renderer the bubble surface is estimated, never
// smaller than the measured one, for wide Latin, CJK and emoji too.
func TestBubbleSizeEstimateCoversMeasure(t *testing.T) {
	r := testRenderer(t)
	for _, msg := range []string{"Done.", longSummary, longSummary + "\n" + longSummary + " " + longSummary,
		strings.Repeat("W", domain.MaxSummaryRunes), strings.Repeat("漢字", domain.MaxSummaryRunes/2),
		strings.Repeat("😀", domain.MaxSummaryRunes),
		"完了しました 🎉\n" + strings.Repeat("ファイル", 30)} {
		m := doneModel(false, msg)
		mw, mh, err := bubbleSize(r, m)
		require.NoError(t, err)
		ew, eh, err := bubbleSize(nil, m)
		require.NoError(t, err)
		assert.GreaterOrEqual(t, ew, mw, msg)
		assert.GreaterOrEqual(t, eh, mh, msg)
	}
}

// The measured surface holds the bubble and its tail, with the tail on the
// pill's side, and fits the bubble's width.
func TestBubbleViewLayout(t *testing.T) {
	for _, top := range []bool{false, true} {
		r := testRenderer(t)
		m := doneModel(top, longSummary)
		w, h, err := bubbleSize(r, m)
		require.NoError(t, err)
		m.bubbleAt = time.Now().Add(-time.Second) // settled
		renderAt(t, r, int(w), int(h), m, bubbleNow)

		mid := float64(w) / 2
		down := func(i int) (float64, float64) { return mid, float64(i) + 0.5 }
		bTop, bBottom, ok := span(r, "bubble", int(h), down)
		require.True(t, ok, "bubble drawn")
		tTop, tBottom, ok := span(r, "tail", int(h), down)
		require.True(t, ok, "tail drawn")
		assert.Equal(t, tailH-1, tBottom-tTop)
		// Settled, the bubble rests bubbleSlide from the pill's side.
		if top {
			assert.Equal(t, bubbleSlide, tTop, "tail toward the pill, above")
			assert.Equal(t, tBottom+1, bTop)
			assert.Equal(t, int(h)-1, bBottom)
		} else {
			assert.Equal(t, int(h)-1-bubbleSlide, tBottom, "tail toward the pill, below")
			assert.Equal(t, bBottom+1, tTop)
			assert.Equal(t, 0, bTop)
		}
		row := float64(bTop+bBottom) / 2
		l, rr, ok := span(r, "bubble", int(w), func(i int) (float64, float64) { return float64(i) + 0.5, row })
		require.True(t, ok)
		assert.Equal(t, 0, l)
		assert.Equal(t, int(w)-1, rr, "the surface fits the bubble's width")
		assert.Greater(t, bBottom-bTop, 3*21, "several lines")
	}
}

// Before its surface first draws, the bubble sits against the pill side
// even in a surface taller than it (an estimated size).
func TestBubbleViewFillsTowardPill(t *testing.T) {
	r := testRenderer(t)
	m := doneModel(false, "Done.")
	m.bubbleAt = time.Now().Add(-time.Second)
	renderAt(t, r, bubbleMaxW, 300, m, bubbleNow)
	_, tBottom, ok := span(r, "tail", 300, func(i int) (float64, float64) { return bubbleMaxW / 2, float64(i) + 0.5 })
	require.True(t, ok)
	assert.Equal(t, 299-bubbleSlide, tBottom)
}

// The slide starts against the pill and ends bubbleSlide away from it.
func TestBubbleSlide(t *testing.T) {
	r := testRenderer(t)
	m := doneModel(false, "Done.")
	w, h, err := bubbleSize(r, m)
	require.NoError(t, err)
	tailEnd := func(now time.Time) int {
		r.Resize(int(w), int(h), 1)
		r.Invalidate() // the model is the same, the time is not
		var out nefergui.Output
		_, err := r.Render(&out, m, func(f *nefergui.Frame, m *model) { bubbleView(f, m, now, true) })
		require.NoError(t, err)
		_, end, ok := span(r, "tail", int(h), func(i int) (float64, float64) { return float64(w) / 2, float64(i) + 0.5 })
		require.True(t, ok)
		return end
	}
	start := time.Now()
	m.bubbleAt = start
	assert.Equal(t, int(h)-1, tailEnd(start))
	mid := tailEnd(start.Add(bubbleIn / 2))
	assert.Less(t, mid, int(h)-1)
	assert.Greater(t, mid, int(h)-1-bubbleSlide)
	assert.Equal(t, int(h)-1-bubbleSlide, tailEnd(start.Add(bubbleIn)))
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

func TestBubbleSizeIncludesBorder(t *testing.T) {
	for _, tc := range []struct {
		name string
		r    *nefergui.Renderer
	}{
		{"estimate", nil},
		{"measure", testRenderer(t)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m := doneModel(false, "Short message.")
			w, h, err := bubbleSize(tc.r, m)
			require.NoError(t, err)
			for _, phase := range []domain.Phase{domain.PhaseError, domain.PhaseConfirm} {
				m.set(domain.View{Phase: phase, Message: m.v.Message}, time.Now())
				bw, bh, err := bubbleSize(tc.r, m)
				require.NoError(t, err)
				assert.Equal(t, h+2*bubbleBorder, bh)
				if tc.r != nil {
					assert.Equal(t, w+2*bubbleBorder, bw)
				} else {
					assert.Equal(t, w, bw, "estimate already reserves maximum width")
				}
			}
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
