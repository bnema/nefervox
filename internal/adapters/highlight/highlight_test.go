package highlight

import (
	"math"
	"testing"

	"bnema.dev/neferclient"
	"bnema.dev/nefergui"
	"bnema.dev/nefergui/neferguitest"
	"github.com/stretchr/testify/require"

	"bnema.dev/nefervox/internal/domain"
)

func testRenderer(t *testing.T) *nefergui.Renderer {
	t.Helper()
	r, err := neferguitest.NewRenderer(base)
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, r.Close()) })
	return r
}

const menuLabel = "Menu > Téléchargements"

// screen returns b, surface-local in cfg, in output pixels.
func screen(cfg neferclient.LayerConfig, b box) box {
	return box{b.X + int(cfg.Margin[3]), b.Y + int(cfg.Margin[0]), b.W, b.H}
}

func inside(outer, b box) bool {
	return b.X >= outer.X && b.Y >= outer.Y && b.right() <= outer.right() && b.bottom() <= outer.bottom()
}

func overlaps(a, b box) bool {
	return a.X < b.right() && b.X < a.right() && a.Y < b.bottom() && b.Y < a.bottom()
}

// requireLayout checks what holds for every highlight: a click-through
// surface on the output holding the ring and the whole callout, the ring
// around the target with a gap, the callout outside the ring with its tail
// between them.
func requireLayout(t *testing.T, h domain.Highlight, cfg neferclient.LayerConfig, m model, lw, lh int) {
	t.Helper()
	require.Equal(t, h.Output, cfg.Output)
	require.Equal(t, neferclient.KeyboardNone, cfg.Keyboard)
	require.NotNil(t, cfg.InputRects)
	require.Empty(t, cfg.InputRects, "click-through")
	surface := box{0, 0, int(cfg.Width), int(cfg.Height)}
	require.True(t, inside(surface, m.Ring), "ring %v in surface %v", m.Ring, surface)

	t1 := h.Rect
	target := box{t1.X, t1.Y, t1.W, t1.H}
	ring := screen(cfg, m.Ring)
	// A clear gap of at least ringInflate - ringStroke pixels on every side,
	// except one clipped to the output's edge.
	gap := ringInflate - ringStroke
	clipped := func(edge, limit int) bool { return h.OutputW > 0 && edge == limit }
	require.True(t, clipped(ring.X, 0) || target.X-(ring.X+ringStroke) >= gap, "left gap: target %v ring %v", target, ring)
	require.True(t, clipped(ring.Y, 0) || target.Y-(ring.Y+ringStroke) >= gap, "top gap: target %v ring %v", target, ring)
	require.True(t, clipped(ring.right(), h.OutputW) || ring.right()-ringStroke-target.right() >= gap, "right gap: target %v ring %v", target, ring)
	require.True(t, clipped(ring.bottom(), h.OutputH) || ring.bottom()-ringStroke-target.bottom() >= gap, "bottom gap: target %v ring %v", target, ring)
	if h.OutputW > 0 {
		require.True(t, inside(box{0, 0, h.OutputW, h.OutputH}, ring), "ring %v on the output", ring)
	}
	requireCorners(t, h, target, ring, m.Radius)
	if h.Label == "" {
		require.Equal(t, surface, m.Ring, "ring only")
		return
	}
	require.True(t, inside(surface, m.Callout), "callout %v in surface %v", m.Callout, surface)
	require.GreaterOrEqual(t, m.Callout.W, lw, "label never clipped")
	require.GreaterOrEqual(t, m.Callout.H, lh, "label never clipped")
	require.False(t, overlaps(m.Callout, m.Ring), "callout %v outside ring %v", m.Callout, m.Ring)
	require.True(t, inside(surface, m.Tail))
	require.Equal(t, tailW, m.Tail.W)
	require.GreaterOrEqual(t, m.Tail.X, m.Callout.X+pillRadius, "tail under the pill, off its corner")
	require.LessOrEqual(t, m.Tail.right(), m.Callout.right()-pillRadius)
	if m.TailUp {
		require.Equal(t, m.Ring.bottom()+tailGap, m.Tail.Y)
		require.Equal(t, m.Tail.bottom(), m.Callout.Y)
	} else {
		require.Equal(t, m.Callout.bottom(), m.Tail.Y)
		require.Equal(t, m.Ring.Y-tailGap, m.Tail.bottom())
	}
	// The tail points at the ring: its middle is over the ring's span,
	// as near its centre as the pill allows.
	mid := m.Tail.X + tailW/2
	require.True(t, mid > m.Ring.X+m.Radius/2 && mid < m.Ring.right()-m.Radius/2, "tail %d over ring %v", mid, m.Ring)
	if h.OutputW > 0 {
		out := box{0, 0, h.OutputW, h.OutputH}
		require.True(t, inside(out, screen(cfg, m.Callout)), "callout %v on the output", screen(cfg, m.Callout))
	}
}

// requireCorners checks that the target's corners keep their distance to
// the ring's rounded inner edge: inside a circle, or at least
// ringInflate - ringStroke from every inner corner arc of a rounded
// rectangle whose two sides there are not clipped to the output.
func requireCorners(t *testing.T, h domain.Highlight, target, ring box, radius int) {
	t.Helper()
	corners := [][2]int{{target.X, target.Y}, {target.right(), target.Y}, {target.X, target.bottom()}, {target.right(), target.bottom()}}
	if radius > clippedRadius && radius >= ring.W/2 { // a circle
		cx, cy, rr := float64(ring.X)+float64(ring.W)/2, float64(ring.Y)+float64(ring.H)/2, float64(ring.W)/2-ringStroke
		for _, p := range corners {
			dx, dy := float64(p[0])-cx, float64(p[1])-cy
			require.Less(t, dx*dx+dy*dy, rr*rr, "corner %v inside the circle", p)
		}
		return
	}
	// The inner edge's corner arc has radius radius - ringStroke (at least
	// 0) around the centre of the outer arc.
	inner := float64(max(0, radius-ringStroke))
	gap := float64(ringInflate - ringStroke)
	for i, p := range corners {
		left, top := i%2 == 0, i < 2
		cx, cy := float64(ring.right()-radius), float64(ring.bottom()-radius)
		if left {
			cx = float64(ring.X + radius)
		}
		if top {
			cy = float64(ring.Y + radius)
		}
		if h.OutputW > 0 && ((left && ring.X == 0) || (!left && ring.right() == h.OutputW) ||
			(top && ring.Y == 0) || (!top && ring.bottom() == h.OutputH)) {
			continue
		}
		dx, dy := float64(p[0])-cx, float64(p[1])-cy
		if (dx < 0) != left || (dy < 0) != top {
			continue // not in the corner's quadrant: the straight sides apply
		}
		d := math.Hypot(dx, dy)
		require.GreaterOrEqual(t, inner-d, gap-1e-9, "corner %v clear of the ring's corner (radius %d)", p, radius)
	}
}

func TestPlanSmallTarget(t *testing.T) {
	r := testRenderer(t)
	lw, lh := labelSize(r, menuLabel)
	// The owner's Firefox menu button: 16x16 image pixels, 35x36 on DP-1.
	h := domain.Highlight{Output: "DP-1", OutputW: 5120, OutputH: 1440, Rect: domain.Rect{X: 5065, Y: 63, W: 35, H: 36}, Label: menuLabel}
	cfg, m := plan(h, lw, lh)
	requireLayout(t, h, cfg, m, lw, lh)
	ring := screen(cfg, m.Ring)
	require.Equal(t, box{5059, 57, 47, 48}, ring, "inflated by 6px")
	require.Equal(t, ringInflate, m.Radius)
	require.True(t, m.TailUp, "label below")
	require.Equal(t, "flex-end", m.Justify, "shifted left, against the output's right edge")
	require.Equal(t, 5120, screen(cfg, m.Callout).right())

	// A target under 24px gets a circle at least 32px across, centred on it.
	h.Rect = domain.Rect{X: 5090, Y: 10, W: 16, H: 16}
	cfg, m = plan(h, lw, lh)
	requireLayout(t, h, cfg, m, lw, lh)
	ring = screen(cfg, m.Ring)
	require.Equal(t, box{5080, 0, 36, 36}, ring)
	require.Equal(t, 18, m.Radius, "a circle")
	require.True(t, m.TailUp)

	h.Rect = domain.Rect{X: 500, Y: 500, W: 4, H: 4}
	_, m = plan(h, lw, lh)
	require.Equal(t, box{0, 0, minRing, minRing}, box{0, 0, m.Ring.W, m.Ring.H}, "the minimum ring")
	require.Equal(t, "center", m.Justify)
}

func TestPlanMediumTarget(t *testing.T) {
	r := testRenderer(t)
	lw, lh := labelSize(r, "Downloads")
	h := domain.Highlight{Output: "DP-1", OutputW: 1920, OutputH: 1080, Rect: domain.Rect{X: 860, Y: 500, W: 200, H: 80}, Label: "Downloads"}
	cfg, m := plan(h, lw, lh)
	requireLayout(t, h, cfg, m, lw, lh)
	require.Equal(t, box{854, 494, 212, 92}, screen(cfg, m.Ring))
	require.Equal(t, ringInflate, m.Radius)
	require.True(t, m.TailUp)
	require.Equal(t, int32(212), cfg.Width, "the label is narrower than the ring")
	require.Equal(t, int32(92+tailGap+tailH+lh), cfg.Height)
	require.Equal(t, 960, screen(cfg, m.Tail).X+tailW/2, "the tail at the ring's centre")

	// Ring only: the surface is the ring.
	h.Label = ""
	cfg, m = plan(h, lw, lh)
	requireLayout(t, h, cfg, m, lw, lh)
	require.Equal(t, [4]int32{494, 0, 0, 854}, cfg.Margin)
	require.Equal(t, [2]int32{212, 92}, [2]int32{cfg.Width, cfg.Height})
}

func TestPlanOutputEdges(t *testing.T) {
	r := testRenderer(t)
	lw, lh := labelSize(r, menuLabel)
	for name, tc := range map[string]struct {
		rect    domain.Rect
		up      bool
		justify string
	}{
		"bottom flips above":       {domain.Rect{X: 900, Y: 1050, W: 30, H: 24}, false, "center"},
		"bottom-left":              {domain.Rect{X: 2, Y: 1060, W: 16, H: 16}, false, "flex-start"},
		"bottom-right":             {domain.Rect{X: 1910, Y: 1060, W: 10, H: 16}, false, "flex-end"},
		"top-left":                 {domain.Rect{X: 0, Y: 0, W: 16, H: 16}, true, "flex-start"},
		"left":                     {domain.Rect{X: 5, Y: 400, W: 40, H: 30}, true, "flex-start"},
		"wide target, label below": {domain.Rect{X: 0, Y: 30, W: 1920, H: 40}, true, "center"},
	} {
		t.Run(name, func(t *testing.T) {
			h := domain.Highlight{Output: "DP-1", OutputW: 1920, OutputH: 1080, Rect: tc.rect, Label: menuLabel}
			cfg, m := plan(h, lw, lh)
			requireLayout(t, h, cfg, m, lw, lh)
			require.Equal(t, tc.up, m.TailUp)
			require.Equal(t, tc.justify, m.Justify)
			unknown := h
			unknown.OutputW, unknown.OutputH = 0, 0
			if whole, _ := ringBox(unknown); whole != screen(cfg, m.Ring) {
				require.Equal(t, clippedRadius, m.Radius, "a clipped ring has tight corners")
			}
		})
	}
}

// A window filling the output: the ring is kept on the output and the
// label, fitting on neither side, sits inside the ring's bottom edge.
func TestPlanFullOutput(t *testing.T) {
	r := testRenderer(t)
	lw, lh := labelSize(r, "here")
	h := domain.Highlight{Output: "HDMI-A-1", OutputW: 1920, OutputH: 1080, Rect: domain.Rect{W: 1920, H: 1080}, Label: "here"}
	cfg, m := plan(h, lw, lh)
	require.Equal(t, [4]int32{0, 0, 0, 0}, cfg.Margin)
	require.Equal(t, [2]int32{1920, 1080}, [2]int32{cfg.Width, cfg.Height})
	require.Equal(t, box{0, 0, 1920, 1080}, m.Ring)
	require.Zero(t, m.Tail.W, "no tail")
	require.True(t, inside(box{ringStroke, ringStroke, 1920 - 2*ringStroke, 1080 - 2*ringStroke}, m.Callout), "inside the ring")
	require.Equal(t, 1080-ringStroke-pillInset, m.Callout.bottom())
}

// A narrow window as tall as the output: the label sits inside the ring,
// clear of its stroke on every side.
func TestPlanNarrowFullHeight(t *testing.T) {
	r := testRenderer(t)
	lw, lh := labelSize(r, "Terminal")
	h := domain.Highlight{Output: "DP-1", OutputW: 1920, OutputH: 1080, Rect: domain.Rect{X: 1700, Y: 0, W: 220, H: 1080}, Label: "Terminal"}
	cfg, m := plan(h, lw, lh)
	ring := screen(cfg, m.Ring)
	require.Equal(t, box{1694, 0, 226, 1080}, ring)
	require.Zero(t, m.Tail.W, "no tail")
	in := ringStroke + pillInset
	require.True(t, inside(box{m.Ring.X + in, m.Ring.Y + in, m.Ring.W - 2*in, m.Ring.H - 2*in}, m.Callout), "callout %v inside ring %v", m.Callout, m.Ring)

	// A label wider than the ring stays on the output instead.
	h.Rect = domain.Rect{X: 1900, Y: 0, W: 20, H: 1080}
	cfg, m = plan(h, lw, lh)
	require.Zero(t, m.Tail.W)
	c := screen(cfg, m.Callout)
	require.True(t, inside(box{0, 0, 1920, 1080}, c), "callout %v on the output", c)
	require.Equal(t, 1920, c.right())
}

// Without the output size the label goes below and nothing is clipped.
func TestPlanUnknownOutput(t *testing.T) {
	h := domain.Highlight{Output: "DP-1", Rect: domain.Rect{X: 3, Y: 40, W: 250, H: 160}, Label: "Downloads"}
	lw, lh := labelSize(nil, h.Label)
	cfg, m := plan(h, lw, lh)
	requireLayout(t, h, cfg, m, lw, lh)
	require.True(t, m.TailUp)
	require.Equal(t, box{-3, 34, 262, 172}, screen(cfg, m.Ring), "not clipped")
	require.Equal(t, int32(-3), cfg.Margin[3])
}

func TestValidate(t *testing.T) {
	require.NoError(t, validate(domain.Highlight{Output: "DP-1", Rect: domain.Rect{X: -5, W: 1, H: 1}}))
	for _, h := range []domain.Highlight{
		{Rect: domain.Rect{W: 1, H: 1}},
		{Output: "DP-1", Rect: domain.Rect{W: 0, H: 1}},
		{Output: "DP-1", Rect: domain.Rect{W: 1, H: maxCoord + 1}},
		{Output: "DP-1", Rect: domain.Rect{X: -maxCoord - 1, W: 1, H: 1}},
		{Output: "DP-1", OutputW: -1, Rect: domain.Rect{W: 1, H: 1}},
	} {
		require.Error(t, validate(h), "%+v", h)
	}
}

// The estimate is never smaller than the measured label.
func TestLabelEstimateCoversMeasure(t *testing.T) {
	r := testRenderer(t)
	for _, label := range []string{"x", "Downloads", menuLabel, "WWWWWWWWWWWWWWWWWWWWWWWWWWWWWWWWWWWWWWWW", "ダウンロードフォルダを開いてください", "😀😀😀"} {
		mw, mh := labelSize(r, label)
		ew, eh := labelSize(nil, label)
		require.GreaterOrEqual(t, ew, mw, label)
		require.GreaterOrEqual(t, eh, mh, label)
	}
}

// span is the extent of keyed element key along a line of the last
// committed layout.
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

// The view draws the ring, tail and pill where plan put them, and the pill
// shows the whole label.
func TestViewLayout(t *testing.T) {
	r := testRenderer(t)
	for _, h := range []domain.Highlight{
		{Output: "DP-1", OutputW: 5120, OutputH: 1440, Rect: domain.Rect{X: 5065, Y: 63, W: 35, H: 36}, Label: menuLabel},
		{Output: "DP-1", OutputW: 1920, OutputH: 1080, Rect: domain.Rect{X: 900, Y: 1050, W: 30, H: 24}, Label: menuLabel},
		{Output: "DP-1", OutputW: 1920, OutputH: 1080, Rect: domain.Rect{X: 860, Y: 500, W: 200, H: 80}},
		{Output: "DP-1", OutputW: 1920, OutputH: 1080, Rect: domain.Rect{X: 0, Y: 500, W: 8, H: 8}, Label: "x"},
	} {
		lw, lh := 0, 0
		if h.Label != "" {
			lw, lh = labelSize(r, h.Label)
		}
		cfg, m := plan(h, lw, lh)
		requireLayout(t, h, cfg, m, lw, lh)
		w, ht := int(cfg.Width), int(cfg.Height)
		r.Resize(w, ht, 1)
		r.Invalidate()
		var out nefergui.Output
		ok, err := r.Render(&out, &m, view)
		require.NoError(t, err)
		require.True(t, ok)
		require.NoError(t, r.Released(out.Buffer))
		require.Empty(t, out.InputRects, "click-through")

		ringMidY := float64(m.Ring.Y) + float64(m.Ring.H)/2
		across := func(i int) (float64, float64) { return float64(i) + 0.5, ringMidY }
		lo, hi, ok := span(r, ringKey, w, across)
		require.True(t, ok)
		require.Equal(t, [2]int{m.Ring.X, m.Ring.right() - 1}, [2]int{lo, hi}, "ring %+v", h)
		require.False(t, r.HitWithin(float64(m.Ring.X+m.Ring.W/2), ringMidY, labelKey), "the target is not covered")

		if h.Label == "" {
			require.False(t, r.HitWithin(float64(w)/2, float64(ht)/2, tailKey))
			continue
		}
		labelY := float64(m.Callout.Y) + float64(lh)/2
		lo, hi, ok = span(r, labelKey, w, func(i int) (float64, float64) { return float64(i) + 0.5, labelY })
		require.True(t, ok)
		require.InDelta(t, lw, hi-lo+1, 1, "the whole measured label, ±1 rounding")
		require.GreaterOrEqual(t, lo, m.Callout.X)
		require.Less(t, hi, m.Callout.right())
		tailY := float64(m.Tail.Y) + float64(m.Tail.H)/2
		require.True(t, r.HitWithin(float64(m.Tail.X)+tailW/2, tailY, tailKey), "tail")
	}
}

func TestClearAndCloseWithoutDisplay(t *testing.T) {
	h := Start("/unused/wayland-socket")
	t.Cleanup(func() { require.NoError(t, h.Close()) })
	require.NoError(t, h.Clear())
	require.NoError(t, h.Close())
	require.NoError(t, h.Clear())
	require.ErrorContains(t, h.Show(t.Context(), domain.Highlight{Output: "DP-1", Rect: domain.Rect{W: 20, H: 20}}), "closed")
}
