package desktop

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"image/png"
	"math/rand/v2"
	"testing"

	"bnema.dev/neferclient/capture"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"

	"bnema.dev/nefervox/internal/domain"
	desktopmocks "bnema.dev/nefervox/internal/mocks/desktop"
)

const formatXRGB8888 = 1

func fill(w, h int, pixel func(x, y int) [4]byte) func(context.Context, capture.Toplevel, *capture.Frame) {
	return func(_ context.Context, _ capture.Toplevel, f *capture.Frame) {
		f.Resize(w, h, w*4, formatXRGB8888)
		for y := range h {
			for x := range w {
				p := pixel(x, y)
				copy(f.Pix[y*f.Stride+x*4:], p[:])
			}
		}
	}
}

func TestLookMatchesWindowID(t *testing.T) {
	c := desktopmocks.NewMockCapturer(t)
	tops := []capture.Toplevel{
		{ID: 1, Identifier: "neferwl-31-2", AppID: "foot"},
		{ID: 2, Identifier: "neferwl-310-1", AppID: "foot"},
		{ID: 3, Identifier: "other-3-1", AppID: "foot"},
		{ID: 4, Identifier: "neferwl-3-7", AppID: "firefox"},
	}
	c.EXPECT().Toplevels(mock.Anything).Return(tops, nil).Once()
	c.EXPECT().Capture(mock.Anything, tops[3], mock.Anything).
		Run(fill(4, 2, func(x, _ int) [4]byte { return [4]byte{0x10, 0x20, byte(0x30 + x), 0} })).
		Return(nil).Once()

	res, err := newLooker(c).look(context.Background(), 3)
	require.NoError(t, err)
	require.Equal(t, "image of window 3 attached (4x2 px)", res.Text)
	img, err := png.Decode(bytes.NewReader(res.Image))
	require.NoError(t, err)
	require.Equal(t, 4, img.Bounds().Dx())
	r, g, b, a := img.At(2, 1).RGBA()
	require.Equal(t, [4]uint32{0x32, 0x20, 0x10, 0xff}, [4]uint32{r >> 8, g >> 8, b >> 8, a >> 8})
}

func TestLookGoneWindow(t *testing.T) {
	t.Run("not listed", func(t *testing.T) {
		c := desktopmocks.NewMockCapturer(t)
		c.EXPECT().Toplevels(mock.Anything).Return([]capture.Toplevel{{ID: 1, Identifier: "neferwl-4-1"}}, nil).Once()
		_, err := newLooker(c).look(context.Background(), 5)
		require.ErrorIs(t, err, domain.ErrStaleTarget)
	})
	t.Run("closed during capture", func(t *testing.T) {
		c := desktopmocks.NewMockCapturer(t)
		c.EXPECT().Toplevels(mock.Anything).Return([]capture.Toplevel{{ID: 1, Identifier: "neferwl-5-1"}}, nil).Once()
		c.EXPECT().Capture(mock.Anything, mock.Anything, mock.Anything).Return(capture.ErrGone).Once()
		_, err := newLooker(c).look(context.Background(), 5)
		require.ErrorIs(t, err, domain.ErrStaleTarget)
		require.NotErrorIs(t, err, domain.ErrActionFailed)
	})
}

func TestLookDenied(t *testing.T) {
	c := desktopmocks.NewMockCapturer(t)
	c.EXPECT().Toplevels(mock.Anything).Return([]capture.Toplevel{{ID: 1, Identifier: "neferwl-5-1"}}, nil).Once()
	c.EXPECT().Capture(mock.Anything, mock.Anything, mock.Anything).
		Return(fmt.Errorf("frame: %w", capture.ErrDenied)).Once()
	l := newLooker(c)
	_, err := l.look(context.Background(), 5)
	require.ErrorIs(t, err, domain.ErrActionFailed)
	require.ErrorContains(t, err, "/etc/neferwl/capture-allow")
	_, err = l.area(5, domain.Rect{W: 1, H: 1}, domain.Rect{W: 10, H: 10}, 1)
	require.ErrorIs(t, err, domain.ErrActionFailed, "no image, no area")
}

func TestLookCanceled(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	c := desktopmocks.NewMockCapturer(t)
	c.EXPECT().Toplevels(mock.Anything).Return(nil, ctx.Err()).Once()
	_, err := newLooker(c).look(ctx, 5)
	require.ErrorIs(t, err, context.Canceled)
	require.NotErrorIs(t, err, domain.ErrActionFailed)
}

func TestLookDownscalesLargeImages(t *testing.T) {
	rng := rand.New(rand.NewPCG(1, 2))
	c := desktopmocks.NewMockCapturer(t)
	c.EXPECT().Toplevels(mock.Anything).Return([]capture.Toplevel{{ID: 1, Identifier: "neferwl-9-1"}}, nil).Once()
	c.EXPECT().Capture(mock.Anything, mock.Anything, mock.Anything).
		Run(fill(1000, 800, func(int, int) [4]byte {
			v := rng.Uint32()
			return [4]byte{byte(v), byte(v >> 8), byte(v >> 16), 0}
		})).
		Return(nil).Once()

	l := newLooker(c)
	res, err := l.look(context.Background(), 9)
	require.NoError(t, err)
	require.LessOrEqual(t, len(res.Image), maxImageBytes)
	cfg, err := png.DecodeConfig(bytes.NewReader(res.Image))
	require.NoError(t, err)
	s := l.sizes[9]
	require.Greater(t, s.factor, 1)
	require.Equal(t, [2]int{ceilDiv(1000, s.factor), ceilDiv(800, s.factor)}, [2]int{cfg.Width, cfg.Height})
	require.Equal(t, lookSize{frameW: 1000, frameH: 800, factor: s.factor}, s)
}

func TestStartFactor(t *testing.T) {
	for _, tc := range []struct{ w, h, want int }{
		{1, 1, 1},
		{1024, 1024, 1}, // exactly 4×maxImageBytes raw
		{1025, 1024, 2}, // one column over
		{3840, 2160, 4}, // 4K: 1920×1080 is still too large
		{7680, 4320, 8},
	} {
		require.Equal(t, tc.want, startFactor(tc.w, tc.h), "%dx%d", tc.w, tc.h)
		f := tc.want
		require.LessOrEqual(t, ceilDiv(tc.w, f)*ceilDiv(tc.h, f)*4, 4*maxImageBytes)
		if f > 1 {
			require.Greater(t, ceilDiv(tc.w, f/2)*ceilDiv(tc.h, f/2)*4, 4*maxImageBytes, "smallest factor")
		}
	}
}

func TestScaleFrame(t *testing.T) {
	const formatARGB8888 = 0
	for _, tc := range []struct {
		name   string
		format uint32
		stride int // bytes per source row; wider than w*4 adds padding
		want   [4]byte
	}{
		// Block of 2×2 pixels B,G,R,A = (0,0,0,0x00) (40,80,120,0x40) x2 rows.
		{"xrgb ignores alpha", formatXRGB8888, 4 * 4, [4]byte{60, 40, 20, 0xff}},
		{"argb averages alpha", formatARGB8888, 4 * 4, [4]byte{60, 40, 20, 0x20}},
		{"argb wider stride", formatARGB8888, 4*4 + 12, [4]byte{60, 40, 20, 0x20}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			l := newLooker(nil)
			const w, h = 4, 2
			l.frame.Resize(w, h, tc.stride, tc.format)
			for i := range l.frame.Pix {
				l.frame.Pix[i] = 0xee // padding must never be read
			}
			for y := range h {
				for x := range w {
					px := [4]byte{}
					if x%2 == 1 {
						px = [4]byte{40, 80, 120, 0x40}
					}
					copy(l.frame.Pix[y*tc.stride+x*4:], px[:])
				}
			}
			l.scaleFrame(2, 2, 1)
			require.Equal(t, 2*4, l.img.Stride)
			for x := range 2 {
				require.Equal(t, tc.want[:], l.img.Pix[x*4:x*4+4], "pixel %d", x)
			}
		})
	}
}

func TestAreaMapping(t *testing.T) {
	// A 800x600 logical window at scale 1.25 whose buffer is 990x740:
	// frame/scale = 792x592, so inset = (8, 8)/2 = (4, 4).
	rect := domain.Rect{X: 100, Y: 50, W: 800, H: 600}
	size := lookSize{frameW: 990, frameH: 740, factor: 1}
	for _, tc := range []struct {
		name   string
		size   lookSize
		area   domain.Rect
		want   domain.Rect
		inside bool
	}{
		// x: 100+4+125/1.25 = 204 .. 100+4+375/1.25 = 404; y: 50+4+200 = 254 .. 50+4+240 = 294.
		{"scale and inset", size, domain.Rect{X: 125, Y: 250, W: 250, H: 50}, domain.Rect{X: 204, Y: 254, W: 200, H: 40}, true},
		// Image pixels are 2 frame pixels: x 62*2/1.25 = 99.2 → 203.2 .. 187*2/1.25 = 299.2 → 403.2.
		{"downscaled image", lookSize{990, 740, 2}, domain.Rect{X: 62, Y: 125, W: 125, H: 25}, domain.Rect{X: 203, Y: 254, W: 201, H: 40}, true},
		// The image origin maps to the inset; the far edge is clamped to the window.
		{"whole image", size, domain.Rect{X: 0, Y: 0, W: 5000, H: 5000}, domain.Rect{X: 104, Y: 54, W: 796, H: 596}, true},
		// A buffer larger than the window (1050/1.25 = 840 > 800): inset -20, clamped to the rect.
		{"clamped to the window", lookSize{1050, 800, 1}, domain.Rect{X: 0, Y: 0, W: 1050, H: 800}, rect, true},
		{"outside the window", size, domain.Rect{X: 2000, Y: 0, W: 10, H: 10}, domain.Rect{}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, ok := mapArea(tc.area, tc.size, rect, 1.25)
			require.Equal(t, tc.inside, ok)
			require.Equal(t, tc.want, got)
		})
	}

	l := newLooker(desktopmocks.NewMockCapturer(t))
	l.sizes[7] = size
	got, err := l.area(7, domain.Rect{X: 125, Y: 250, W: 250, H: 50}, rect, 1.25)
	require.NoError(t, err)
	require.Equal(t, domain.Rect{X: 204, Y: 254, W: 200, H: 40}, got)
	_, err = l.area(7, domain.Rect{X: 2000, Y: 0, W: 10, H: 10}, rect, 1.25)
	require.True(t, errors.Is(err, domain.ErrActionFailed))
}
