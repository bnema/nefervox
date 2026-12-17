package highlight

import (
	"testing"

	"bnema.dev/neferclient"
	"bnema.dev/nefergui"
	"bnema.dev/nefergui/neferguitest"
	"github.com/stretchr/testify/require"

	"bnema.dev/nefervox/internal/domain"
)

func TestLayer(t *testing.T) {
	cfg, err := layer(domain.Highlight{Output: "DP-1", Rect: domain.Rect{X: 3, Y: 40, W: 250, H: 160}})
	require.NoError(t, err)
	require.Equal(t, neferclient.LayerConfig{
		Output: "DP-1", Namespace: "nefervox-highlight", Level: neferclient.LayerOverlay,
		Anchors: neferclient.AnchorTop | neferclient.AnchorLeft, Keyboard: neferclient.KeyboardNone,
		ExclusiveZone: -1, InputRects: []neferclient.Rect{},
		Margin: [4]int32{32, 0, 0, -5}, Width: 266, Height: 176,
	}, cfg)
	_, err = layer(domain.Highlight{Rect: domain.Rect{W: 1, H: 1}})
	require.Error(t, err)
	_, err = layer(domain.Highlight{Output: "DP-1", Rect: domain.Rect{W: 0, H: 1}})
	require.Error(t, err)
}

// The ring fills the surface inside its padding, and the label sits at its
// top-left corner only when set.
func TestViewLayout(t *testing.T) {
	r, err := neferguitest.NewRenderer(nefergui.RendererConfig{Transparent: true})
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, r.Close()) })
	const w, h = 266, 176
	r.Resize(w, h, 1)
	var out nefergui.Output
	for _, label := range []string{"", "Downloads", ""} {
		r.Invalidate()
		ok, err := r.Render(&out, &label, view)
		require.NoError(t, err)
		require.True(t, ok)
		require.NoError(t, r.Released(out.Buffer))
		require.Equal(t, [2]int32{w, h}, [2]int32{out.Width, out.Height})

		require.False(t, r.HitWithin(padding/2, h/2, ringKey), "padding is outside the ring")
		require.True(t, r.HitWithin(padding+1, h/2, ringKey), "left border")
		require.True(t, r.HitWithin(w-padding-1, h/2, ringKey), "right border")
		require.True(t, r.HitWithin(w/2, h-padding-1, ringKey), "bottom border")
		require.Equal(t, label != "", r.HitWithin(padding+12, padding+12, labelKey), "label %q", label)
		require.False(t, r.HitWithin(w/2, h/2, labelKey))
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
