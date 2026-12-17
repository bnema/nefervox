package highlight_test

import (
	"context"
	"errors"
	"testing"

	"bnema.dev/neferclient"
	"bnema.dev/nefergui"
	"bnema.dev/nefergui/neferguitest"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"

	"bnema.dev/nefervox/internal/adapters/highlight"
	"bnema.dev/nefervox/internal/domain"
	highlighthostmocks "bnema.dev/nefervox/internal/mocks/highlighthost"
)

const menuLabel = "Menu > Téléchargements"

var labelled = domain.Highlight{Output: "DP-1", OutputW: 1920, OutputH: 1080, Rect: domain.Rect{X: 1890, Y: 14, W: 16, H: 16}, Label: menuLabel}

func renderer(t *testing.T) *nefergui.Renderer {
	t.Helper()
	r, err := neferguitest.NewRenderer(nefergui.RendererConfig{Transparent: true})
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, r.Close()) })
	return r
}

// sized matches the layer config of region with a label of w x h.
func sized(region domain.Highlight, w, h int) any {
	want := highlight.LayerFor(region, w, h)
	return mock.MatchedBy(func(cfg neferclient.LayerConfig) bool {
		return cfg.Width == want.Width && cfg.Height == want.Height && cfg.Margin == want.Margin
	})
}

// idle lets s be read and drawn by run's loop any number of times.
func idle(s *highlighthostmocks.MockLayer) {
	s.EXPECT().Wake().Return(nil).Maybe()
	s.EXPECT().Timer().Return(nil).Maybe()
	s.EXPECT().Closed().Return(false).Maybe()
	s.EXPECT().Renderer().Return(nil).Maybe()
	s.EXPECT().Draw().Return(nil).Maybe()
}

func TestWorkerRemeasuresTheEstimate(t *testing.T) {
	r := renderer(t)
	host := highlighthostmocks.NewMockLayerHost(t)
	estimate, measured := highlighthostmocks.NewMockLayer(t), highlighthostmocks.NewMockLayer(t)
	w := highlight.NewWorkerDriver(t.Context(), host)
	ew, eh := highlight.LabelSize(nil, menuLabel)
	mw, mh := highlight.LabelSize(r, menuLabel)
	require.NotEqual(t, [2]int{ew, eh}, [2]int{mw, mh})

	host.EXPECT().Open(sized(labelled, ew, eh), mock.Anything).Return(estimate, nil).Once()
	require.NoError(t, w.Show(t.Context(), labelled))

	// No renderer yet (no configure or feedback): drawing waits.
	estimate.EXPECT().Closed().Return(false)
	estimate.EXPECT().Renderer().Return(nil).Once()
	estimate.EXPECT().Draw().Return(nil).Once()
	require.NoError(t, w.Step())

	// The renderer exists: the label is measured with it and the surface
	// reopened at that size before the estimate's first frame.
	estimate.EXPECT().Renderer().Return(r).Once()
	host.EXPECT().Open(sized(labelled, mw, mh), mock.Anything).Return(measured, nil).Once()
	estimate.EXPECT().Close().Return(nil).Once()
	require.NoError(t, w.Step())
	require.Same(t, measured, w.Shown())

	// Measured: drawn as is, never remeasured.
	measured.EXPECT().Closed().Return(false)
	measured.EXPECT().Draw().Return(nil).Twice()
	require.NoError(t, w.Step())
	require.NoError(t, w.Step())

	// The next Show is measured with the shown surface's renderer: no
	// estimate.
	next := labelled
	next.Rect.X = 100
	final := highlighthostmocks.NewMockLayer(t)
	measured.EXPECT().Renderer().Return(r).Once()
	host.EXPECT().Open(sized(next, mw, mh), mock.Anything).Return(final, nil).Once()
	measured.EXPECT().Close().Return(nil).Once()
	require.NoError(t, w.Show(t.Context(), next))
	final.EXPECT().Closed().Return(false)
	final.EXPECT().Draw().Return(nil).Once()
	require.NoError(t, w.Step())
}

// A Show or Clear while the estimate has no renderer replaces it.
func TestWorkerRequestsDuringEstimate(t *testing.T) {
	host := highlighthostmocks.NewMockLayerHost(t)
	first, second := highlighthostmocks.NewMockLayer(t), highlighthostmocks.NewMockLayer(t)
	w := highlight.NewWorkerDriver(t.Context(), host)
	ew, eh := highlight.LabelSize(nil, menuLabel)
	host.EXPECT().Open(sized(labelled, ew, eh), mock.Anything).Return(first, nil).Once()
	require.NoError(t, w.Show(t.Context(), labelled))

	next := labelled
	next.Rect.Y = 500
	first.EXPECT().Renderer().Return(nil).Once()
	host.EXPECT().Open(sized(next, ew, eh), mock.Anything).Return(second, nil).Once()
	first.EXPECT().Close().Return(nil).Once()
	require.NoError(t, w.Show(t.Context(), next))
	require.Same(t, second, w.Shown())
	require.False(t, w.Measured(), "still an estimate")

	second.EXPECT().Close().Return(nil).Once()
	require.NoError(t, w.Clear(t.Context()))
	require.Nil(t, w.Shown())
	require.NoError(t, w.Step(), "nothing to draw")
}

// When the measured surface cannot be opened, the estimate stays and draws.
func TestWorkerKeepsTheEstimateWhenReopenFails(t *testing.T) {
	r := renderer(t)
	host := highlighthostmocks.NewMockLayerHost(t)
	estimate := highlighthostmocks.NewMockLayer(t)
	w := highlight.NewWorkerDriver(t.Context(), host)
	host.EXPECT().Open(mock.Anything, mock.Anything).Return(estimate, nil).Once()
	require.NoError(t, w.Show(t.Context(), labelled))

	estimate.EXPECT().Closed().Return(false)
	estimate.EXPECT().Renderer().Return(r).Once()
	host.EXPECT().Open(mock.Anything, mock.Anything).Return(nil, errors.New("no memory")).Once()
	estimate.EXPECT().Draw().Return(nil).Twice()
	require.NoError(t, w.Step())
	require.Same(t, estimate, w.Shown())
	require.NoError(t, w.Step(), "measured once: no retry")
}

// A surface the compositor closed is dropped before its remeasure, also
// when releasing it fails, and the worker serves the next Show.
func TestWorkerDropsAClosedEstimate(t *testing.T) {
	host := highlighthostmocks.NewMockLayerHost(t)
	estimate, next := highlighthostmocks.NewMockLayer(t), highlighthostmocks.NewMockLayer(t)
	w := highlight.NewWorkerDriver(t.Context(), host)
	host.EXPECT().Open(mock.Anything, mock.Anything).Return(estimate, nil).Once()
	require.NoError(t, w.Show(t.Context(), labelled))

	estimate.EXPECT().Closed().Return(true).Once()
	estimate.EXPECT().Close().Return(errors.New("gone")).Once()
	require.NoError(t, w.Step())
	require.Nil(t, w.Shown())
	require.NoError(t, w.Step())

	host.EXPECT().Open(mock.Anything, mock.Anything).Return(next, nil).Once()
	require.NoError(t, w.Show(t.Context(), labelled))
	require.Same(t, next, w.Shown())
}

// A Show whose new surface opened succeeds even when the previous surface
// fails to close.
func TestWorkerShowDropsTheOldCloseError(t *testing.T) {
	host := highlighthostmocks.NewMockLayerHost(t)
	old, next := highlighthostmocks.NewMockLayer(t), highlighthostmocks.NewMockLayer(t)
	w := highlight.NewWorkerDriver(t.Context(), host)
	host.EXPECT().Open(mock.Anything, mock.Anything).Return(old, nil).Once()
	require.NoError(t, w.Show(t.Context(), labelled))

	old.EXPECT().Renderer().Return(nil).Once()
	host.EXPECT().Open(mock.Anything, mock.Anything).Return(next, nil).Once()
	old.EXPECT().Close().Return(errors.New("busy")).Once()
	require.NoError(t, w.Show(t.Context(), labelled))
	require.Same(t, next, w.Shown())
}

// A Show cancelled while its surface opens removes that surface.
func TestWorkerCancelledAfterOpen(t *testing.T) {
	host := highlighthostmocks.NewMockLayerHost(t)
	s := highlighthostmocks.NewMockLayer(t)
	w := highlight.NewWorkerDriver(t.Context(), host)
	ctx, cancel := context.WithCancel(t.Context())
	host.EXPECT().Open(mock.Anything, mock.Anything).
		Run(func(neferclient.LayerConfig, func(*nefergui.Frame)) { cancel() }).Return(s, nil).Once()
	s.EXPECT().Close().Return(nil).Once()
	require.ErrorIs(t, w.Show(ctx, labelled), context.Canceled)
	require.Nil(t, w.Shown())
}

// The measured surface replaces the estimate even when the estimate fails
// to close.
func TestWorkerRemeasureDropsTheEstimateCloseError(t *testing.T) {
	r := renderer(t)
	host := highlighthostmocks.NewMockLayerHost(t)
	estimate, measured := highlighthostmocks.NewMockLayer(t), highlighthostmocks.NewMockLayer(t)
	w := highlight.NewWorkerDriver(t.Context(), host)
	host.EXPECT().Open(mock.Anything, mock.Anything).Return(estimate, nil).Once()
	require.NoError(t, w.Show(t.Context(), labelled))

	estimate.EXPECT().Closed().Return(false).Once()
	estimate.EXPECT().Renderer().Return(r).Once()
	mw, mh := highlight.LabelSize(r, menuLabel)
	host.EXPECT().Open(sized(labelled, mw, mh), mock.Anything).Return(measured, nil).Once()
	estimate.EXPECT().Close().Return(errors.New("busy")).Once()
	require.NoError(t, w.Step())
	require.Same(t, measured, w.Shown())
	require.True(t, w.Measured())
}

// A Show whose surface cannot be opened fails alone: the stale highlight is
// removed and the worker serves the next request.
func TestShowFailureKeepsTheWorker(t *testing.T) {
	host := highlighthostmocks.NewMockLayerHost(t)
	host.EXPECT().Wake().Return(nil).Maybe()
	first, last := highlighthostmocks.NewMockLayer(t), highlighthostmocks.NewMockLayer(t)
	idle(first)
	idle(last)
	h := highlight.StartWith(func(context.Context) (highlight.LayerHost, error) { return host, nil })

	plain := labelled
	plain.Label = ""
	host.EXPECT().Open(mock.Anything, mock.Anything).Return(first, nil).Once()
	require.NoError(t, h.Show(t.Context(), plain))

	host.EXPECT().Open(mock.Anything, mock.Anything).Return(nil, errors.New("refused")).Once()
	first.EXPECT().Close().Return(nil).Once()
	require.ErrorContains(t, h.Show(t.Context(), labelled), "highlight: surface: refused")

	host.EXPECT().Open(mock.Anything, mock.Anything).Return(last, nil).Once()
	require.NoError(t, h.Show(t.Context(), plain))

	host.EXPECT().Close().Return(nil).Once()
	last.EXPECT().CloseAfterConn().Return(nil).Once()
	require.NoError(t, h.Close())
}

// A failed dial fails that Show only.
func TestConnectFailureKeepsTheWorker(t *testing.T) {
	host := highlighthostmocks.NewMockLayerHost(t)
	dials := 0
	h := highlight.StartWith(func(context.Context) (highlight.LayerHost, error) {
		if dials++; dials == 1 {
			return nil, errors.New("no display")
		}
		return host, nil
	})
	require.ErrorContains(t, h.Show(t.Context(), labelled), "highlight: connect: no display")
	s := highlighthostmocks.NewMockLayer(t)
	idle(s)
	host.EXPECT().Wake().Return(nil).Maybe()
	host.EXPECT().Open(mock.Anything, mock.Anything).Return(s, nil).Once()
	require.NoError(t, h.Show(t.Context(), labelled))
	s.EXPECT().Close().Return(nil).Once()
	require.NoError(t, h.Clear())
	host.EXPECT().Close().Return(nil).Once()
	require.NoError(t, h.Close())
}
