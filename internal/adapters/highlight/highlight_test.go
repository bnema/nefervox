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

func TestViewRenderKeys(t *testing.T) {
	require.Equal(t, "ring", ringKey)
	require.Equal(t, "label", labelKey)
	r, err := neferguitest.NewRenderer(nefergui.RendererConfig{Transparent: true})
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, r.Close()) })
	r.Resize(266, 176, 1)
	var out nefergui.Output
	for _, label := range []string{"", "Downloads", ""} {
		r.Invalidate()
		ok, err := r.Render(&out, &label, view)
		require.NoError(t, err)
		require.True(t, ok)
		require.NoError(t, r.Released(out.Buffer))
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
