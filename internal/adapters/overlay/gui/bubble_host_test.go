package gui_test

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/rs/zerolog"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"

	"bnema.dev/libnefer/gui"
	"bnema.dev/libnefer/gui/guitest"
	"bnema.dev/libnefer/wayland"
	"bnema.dev/zerowrap"

	overlaygui "bnema.dev/nefervox/internal/adapters/overlay/gui"
	"bnema.dev/nefervox/internal/domain"
	overlaymocks "bnema.dev/nefervox/internal/mocks/overlay"
)

func done(msg string) domain.View { return domain.View{Phase: domain.PhaseDone, Message: msg} }

func renderer(t *testing.T) *gui.Renderer {
	t.Helper()
	r, err := guitest.NewRenderer(gui.RendererConfig{})
	require.NoError(t, err)
	t.Cleanup(func() { _ = r.Close() })
	return r
}

// surface is a bubble surface mock with ID id that tolerates draws.
func surface(t *testing.T, id wayland.SurfaceID, r *gui.Renderer) *overlaymocks.MockBubbleSurface {
	s := overlaymocks.NewMockBubbleSurface(t)
	s.EXPECT().ID().Return(id).Maybe()
	s.EXPECT().Renderer().Return(r).Maybe()
	s.EXPECT().Invalidate().Maybe()
	s.EXPECT().Draw().Return(nil).Maybe()
	return s
}

func logger() (zerowrap.Logger, *bytes.Buffer) { return loggerAt(zerolog.InfoLevel) }

func loggerAt(level zerolog.Level) (zerowrap.Logger, *bytes.Buffer) {
	var buf bytes.Buffer
	return zerowrap.Logger{Logger: zerolog.New(&buf).Level(level)}, &buf
}

// lines decodes the JSON log lines in buf.
func lines(t *testing.T, buf *bytes.Buffer) []map[string]string {
	t.Helper()
	var out []map[string]string
	for line := range bytes.Lines(buf.Bytes()) {
		var m map[string]string
		require.NoError(t, json.Unmarshal(line, &m))
		out = append(out, m)
	}
	return out
}

// layerError is a typed compositor failure, wrapped by the host's callers.
type layerError struct{ msg string }

func (e *layerError) Error() string { return e.msg }

func TestBubbleOpensOnMessage(t *testing.T) {
	host := overlaymocks.NewMockBubbleHost(t)
	log, _ := logger()
	d := overlaygui.NewBubbleDriver(host, log)
	now := time.Now()

	d.Show(domain.View{Phase: domain.PhaseWorking}, now)
	d.Show(done(""), now)
	assert.False(t, d.Open(), "no summary, no bubble")

	s := surface(t, 7, renderer(t))
	host.EXPECT().Open(mock.MatchedBy(func(cfg wayland.LayerConfig) bool {
		return cfg.Namespace == "nefervox-bubble" && cfg.Width > 0 && cfg.Height > 0
	})).Return(s, nil).Once()
	d.Show(done("Firefox est au premier plan."), now)
	require.True(t, d.Open())
	d.Show(done("Firefox est au premier plan."), now) // same text: same surface
	assert.True(t, d.Open())
}

func TestBubbleReplacedOnNewText(t *testing.T) {
	host := overlaymocks.NewMockBubbleHost(t)
	log, _ := logger()
	d := overlaygui.NewBubbleDriver(host, log)
	r := renderer(t)
	first, second := surface(t, 7, r), surface(t, 8, r)
	host.EXPECT().Open(mock.Anything).Return(first, nil).Once()
	now := time.Now()
	d.Show(done("First."), now)
	d.Draw(now) // the first bubble starts its slide
	require.True(t, d.Animate(now))

	first.EXPECT().Close().Return(nil).Once()
	host.EXPECT().Open(mock.Anything).Return(second, nil).Once()
	d.Show(done("Second, a longer summary."), now)
	assert.True(t, d.Open())
	assert.True(t, d.Animate(now), "adding a message starts a slide")
	d.Draw(now)
	assert.True(t, d.Animate(now))
}

func TestBubbleSurvivesMessageLessView(t *testing.T) {
	for _, tc := range []struct {
		name string
		next domain.View
	}{
		{"done without summary", done("")},
		{"recording", domain.View{Phase: domain.PhaseRecording}},
		{"error without message", domain.View{Phase: domain.PhaseError}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			host := overlaymocks.NewMockBubbleHost(t)
			log, _ := logger()
			d := overlaygui.NewBubbleDriver(host, log)
			s := surface(t, 7, renderer(t))
			host.EXPECT().Open(mock.Anything).Return(s, nil).Once()
			d.Show(done("Done."), time.Now())

			d.Show(tc.next, time.Now())
			assert.True(t, d.Open())
		})
	}
}

// The slide starts at the first draw with a renderer and ends; a bubble
// the compositor closed is dropped and stops animating at once.
func TestBubbleAnimateAndCompositorClose(t *testing.T) {
	host := overlaymocks.NewMockBubbleHost(t)
	log, _ := logger()
	d := overlaygui.NewBubbleDriver(host, log)
	s := surface(t, 7, renderer(t))
	host.EXPECT().Open(mock.Anything).Return(s, nil).Once()
	start := time.Now()
	d.Show(done("Done."), start)
	assert.True(t, d.Animate(start))

	d.Draw(start)
	assert.True(t, d.Animate(start.Add(overlaygui.BubbleIn/2)))
	assert.False(t, d.Animate(start.Add(2*overlaygui.BubbleIn)), "settled")

	d.Closed(99) // another surface: ignored
	d.Draw(start)
	assert.True(t, d.Open())

	s.EXPECT().Close().Return(nil).Once()
	d.Closed(7)
	d.Draw(start.Add(overlaygui.BubbleIn / 4))
	assert.False(t, d.Open())
	assert.False(t, d.Animate(start.Add(overlaygui.BubbleIn/4)), "no bubble, no frames")
	assert.False(t, d.PillClosed(), "the pill stays")
}

// Bubble failures are logged with their step and the type of the innermost
// error, and close the bubble; nothing reaches the pill, and the next
// summary gets a new bubble.
func TestBubbleFailuresAreNotFatal(t *testing.T) {
	host := overlaymocks.NewMockBubbleHost(t)
	log, buf := logger()
	d := overlaygui.NewBubbleDriver(host, log)

	host.EXPECT().Open(mock.Anything).Return(nil, fmt.Errorf("layer: %w", &layerError{"no layer shell"})).Once()
	d.Show(done("Done."), time.Now())
	assert.False(t, d.Open())
	logged := lines(t, buf)
	require.Len(t, logged, 1)
	assert.Equal(t, map[string]string{"level": "warn", "component": "overlay", "op": "open", "err": "*gui_test.layerError", "message": "overlay bubble"},
		logged[0], "no error text at info level")

	r := renderer(t)
	s := overlaymocks.NewMockBubbleSurface(t)
	s.EXPECT().ID().Return(7).Maybe()
	s.EXPECT().Renderer().Return(r).Maybe()
	s.EXPECT().Invalidate().Maybe()
	s.EXPECT().Draw().Return(fmt.Errorf("host: render: %w", fmt.Errorf("frame: %w", &layerError{"gpu lost"}))).Once()
	s.EXPECT().Close().Return(errors.New("already gone")).Once()
	host.EXPECT().Open(mock.Anything).Return(s, nil).Once()
	buf.Reset()
	d.Show(done("Another summary."), time.Now())
	require.True(t, d.Open())
	d.Draw(time.Now())
	assert.False(t, d.Open(), "a failed draw drops the bubble")
	logged = lines(t, buf)
	require.Len(t, logged, 2)
	// The failed draw is logged, then closes the bubble, whose close fails
	// in turn.
	assert.Equal(t, "draw", logged[0]["op"])
	assert.Equal(t, "*gui_test.layerError", logged[0]["err"], "the innermost error")
	assert.Equal(t, "close", logged[1]["op"])
	assert.Equal(t, "*errors.errorString", logged[1]["err"])
	assert.False(t, d.PillClosed())

	d.Draw(time.Now()) // no bubble: nothing to do
}

// Debug lines carry the whole error text of a bubble failure.
func TestBubbleFailureTextAtDebug(t *testing.T) {
	host := overlaymocks.NewMockBubbleHost(t)
	log, buf := loggerAt(zerolog.DebugLevel)
	d := overlaygui.NewBubbleDriver(host, log)
	host.EXPECT().Open(mock.Anything).Return(nil, fmt.Errorf("layer: %w", &layerError{"no layer shell"})).Once()
	d.Show(done("Done."), time.Now())

	logged := lines(t, buf)
	require.Len(t, logged, 2)
	assert.Equal(t, "warn", logged[0]["level"])
	assert.Equal(t, "overlay", logged[0]["component"])
	assert.Equal(t, "open", logged[0]["op"])
	assert.Equal(t, "*gui_test.layerError", logged[0]["err"])
	assert.NotContains(t, logged[0], "err_text")
	assert.Equal(t, "debug", logged[1]["level"])
	assert.Equal(t, "layer: no layer shell", logged[1]["err_text"])
}

func TestReportKeepsRendererWhenOlderBubbleExpires(t *testing.T) {
	host := overlaymocks.NewMockBubbleHost(t)
	log, _ := logger()
	d := overlaygui.NewBubbleDriver(host, log)
	now := time.Now()
	older := surface(t, 7, renderer(t))
	host.EXPECT().Open(mock.Anything).Return(older, nil).Once()
	d.Show(done("Older message"), now)
	older.EXPECT().Close().Return(nil).Once()
	report := surface(t, 8, renderer(t))
	host.EXPECT().Open(mock.Anything).Return(report, nil).Once()
	d.Show(domain.View{Phase: domain.PhaseDone, Report: true, Message: "Report"}, now)
	// No extra Open or Close is expected: the renderer that owns the report
	// scroll offset survives when the older card no longer needs space.
	d.Advance(now.Add(time.Hour))
	require.True(t, d.Open())
}
