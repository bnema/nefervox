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

func TestLookImageSize(t *testing.T) {
	for _, tc := range []struct {
		name           string
		frameW, frameH int
		wantW, wantH   int
	}{
		// The window of the field report, once sent as 634x532: the pixel
		// budget binds.
		{"large window", 2535, 2128, 1170, 982},
		// Ultrawide: the long edge binds.
		{"ultrawide", 5120, 2160, 1568, 661},
		{"small window at full size", 800, 600, 800, 600},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := desktopmocks.NewMockCapturer(t)
			c.EXPECT().Toplevels(mock.Anything).Return([]capture.Toplevel{{ID: 1, Identifier: "neferwl-9-1"}}, nil).Once()
			c.EXPECT().Capture(mock.Anything, mock.Anything, mock.Anything).
				Run(fill(tc.frameW, tc.frameH, func(x, y int) [4]byte { return [4]byte{byte(x / 8), byte(y / 8), 0x40, 0} })).
				Return(nil).Once()

			l := newLooker(c)
			res, err := l.look(context.Background(), 9)
			require.NoError(t, err)
			require.LessOrEqual(t, len(res.Image), maxImageBytes)
			cfg, err := png.DecodeConfig(bytes.NewReader(res.Image))
			require.NoError(t, err)
			require.Equal(t, [2]int{tc.wantW, tc.wantH}, [2]int{cfg.Width, cfg.Height})
			require.LessOrEqual(t, max(cfg.Width, cfg.Height), maxImageEdge)
			require.LessOrEqual(t, cfg.Width*cfg.Height, maxImagePixels)
			require.Equal(t, lookSize{frameW: tc.frameW, frameH: tc.frameH, imageW: cfg.Width, imageH: cfg.Height}, l.sizes[9])
			require.Equal(t, fmt.Sprintf("image of window 9 attached (%dx%d px)", cfg.Width, cfg.Height), res.Text)
		})
	}
}

func TestLookShrinksLargePNGs(t *testing.T) {
	// Noise barely compresses: 1000x800 raw is 3.2 MB, so the PNG must
	// shrink below the pixel limits until it fits maxImageBytes.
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
	require.Less(t, cfg.Width, 1000)
	// Not shrunk more than needed: the previous step, about 1/shrinkStep
	// larger per side, held more than maxImageBytes of noise (3 bytes/pixel).
	require.Greater(t, int(float64(cfg.Width)/shrinkStep)*int(float64(cfg.Height)/shrinkStep)*3, maxImageBytes)
	require.Equal(t, lookSize{frameW: 1000, frameH: 800, imageW: cfg.Width, imageH: cfg.Height}, l.sizes[9])
}

func TestTargetSize(t *testing.T) {
	for _, tc := range []struct{ w, h, wantW, wantH int }{
		{1, 1, 1, 1},
		{1568, 700, 1568, 700},   // exactly the long edge
		{1072, 1072, 1072, 1072}, // 1.149 MP
		{1073, 1073, 1072, 1072}, // just over the pixel budget
		{3840, 2160, 1429, 804},
		{2160, 3840, 804, 1429},
		{20000, 1, 1568, 1}, // never below 1 pixel
	} {
		w, h := targetSize(tc.w, tc.h)
		require.Equal(t, [2]int{tc.wantW, tc.wantH}, [2]int{w, h}, "%dx%d", tc.w, tc.h)
		require.LessOrEqual(t, max(w, h), maxImageEdge)
		require.LessOrEqual(t, w*h, maxImagePixels)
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
			l.scaleFrame(2, 1)
			require.Equal(t, 2*4, l.img.Stride)
			for x := range 2 {
				require.Equal(t, tc.want[:], l.img.Pix[x*4:x*4+4], "pixel %d", x)
			}
		})
	}
}

func TestScaleFrameNonIntegerRatio(t *testing.T) {
	// 3 source pixels into 2: output 0 covers source [0, 1.5), output 1
	// covers [1.5, 3). Values 0, 90, 180 give 30 and 150.
	l := newLooker(nil)
	l.frame.Resize(3, 1, 3*4, formatXRGB8888)
	for x, v := range []byte{0, 90, 180} {
		copy(l.frame.Pix[x*4:], []byte{v, v, v, 0})
	}
	l.scaleFrame(2, 1)
	require.Equal(t, []byte{30, 30, 30, 0xff, 150, 150, 150, 0xff}, l.img.Pix)

	// Same ratio, same size: the identity keeps every pixel.
	l.scaleFrame(3, 1)
	require.Equal(t, []byte{0, 0, 0, 0xff, 90, 90, 90, 0xff, 180, 180, 180, 0xff}, l.img.Pix)

	// A uniform frame stays uniform at any ratio (weights sum to 1).
	l.frame.Resize(2535, 7, 2535*4, formatXRGB8888)
	for i := range l.frame.Pix {
		l.frame.Pix[i] = 0x7b
	}
	l.scaleFrame(1170, 3)
	for i, v := range l.img.Pix {
		if i%4 == 3 {
			require.Equal(t, byte(0xff), v, "alpha %d", i)
		} else {
			require.Equal(t, byte(0x7b), v, "channel %d", i)
		}
	}
}

func TestAreaMapping(t *testing.T) {
	// A 800x600 logical window at scale 1.25 whose buffer is 990x740:
	// frame/scale = 792x592, so inset = (8, 8)/2 = (4, 4).
	rect := domain.Rect{X: 100, Y: 50, W: 800, H: 600}
	size := lookSize{frameW: 990, frameH: 740, imageW: 990, imageH: 740}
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
		{"downscaled image", lookSize{990, 740, 495, 370}, domain.Rect{X: 62, Y: 125, W: 125, H: 25}, domain.Rect{X: 203, Y: 254, W: 201, H: 40}, true},
		// Non-integer ratios, different per axis: x 990/660 = 1.5, y 740/400 = 1.85.
		// x: 104 + 100*1.5/1.25 = 224 .. 104 + 300*1.5/1.25 = 464;
		// y: 54 + 100*1.85/1.25 = 202 .. 54 + 120*1.85/1.25 = 231.6 → 232.
		{"non-integer ratio", lookSize{990, 740, 660, 400}, domain.Rect{X: 100, Y: 100, W: 200, H: 20}, domain.Rect{X: 224, Y: 202, W: 240, H: 30}, true},
		// The image origin maps to the inset; the far edge is clamped to the window.
		{"whole image", size, domain.Rect{X: 0, Y: 0, W: 5000, H: 5000}, domain.Rect{X: 104, Y: 54, W: 796, H: 596}, true},
		// A buffer larger than the window (1050/1.25 = 840 > 800): inset -20, clamped to the rect.
		{"clamped to the window", lookSize{1050, 800, 1050, 800}, domain.Rect{X: 0, Y: 0, W: 1050, H: 800}, rect, true},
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
