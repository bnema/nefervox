package desktop

import (
	"fmt"
	"github.com/stretchr/testify/require"
	"testing"
)

const formatXRGB8888 = 1

func TestTargetSize(t *testing.T) {
	for _, tc := range []struct{ w, h, wantW, wantH int }{
		{1, 1, 1, 1},
		{1568, 700, 1568, 700},   // exactly the long edge
		{1072, 1072, 1072, 1072}, // 1.149 MP
		{1073, 1073, 1072, 1072}, // just over the pixel budget
		{3840, 2160, 1429, 804},
		{2160, 3840, 804, 1429},
		{5120, 2160, 1568, 661}, // ultrawide: the edge binds
		// 2093·(1568/2093) rounds down to 1567 in floats: the edge stays 1568.
		{2093, 100, 1568, 74},
		{100, 2093, 74, 1568},
		{20000, 1, 1568, 1}, // never below 1 pixel
	} {
		w, h := targetSize(tc.w, tc.h)
		require.Equal(t, [2]int{tc.wantW, tc.wantH}, [2]int{w, h}, "%dx%d", tc.w, tc.h)
		require.LessOrEqual(t, max(w, h), maxImageEdge)
		require.LessOrEqual(t, w*h, maxImagePixels)
	}
	// The pixel budget holds exactly for every shape near it.
	for w := 1000; w < 1600; w += 7 {
		for h := 700; h < 1300; h += 11 {
			tw, th := targetSize(w, h)
			require.LessOrEqual(t, tw*th, maxImagePixels, "%dx%d", w, h)
			require.LessOrEqual(t, max(tw, th), maxImageEdge, "%dx%d", w, h)
		}
	}
}

func TestShrinkStepReachesOnePixel(t *testing.T) {
	// maxImageBytes is a constant, so look's 1x1 escape is not reachable in
	// tests; this checks the step sequence it relies on.
	for _, start := range [][2]int{{1568, 661}, {1170, 982}, {2, 1}, {1568, 1}, {3, 3}} {
		w, h := start[0], start[1]
		for w > 1 || h > 1 {
			nw, nh := scaledSize(w, h, shrinkStep)
			require.True(t, (nw < w || w == 1) && (nh < h || h == 1), "%dx%d → %dx%d", w, h, nw, nh)
			require.GreaterOrEqual(t, min(nw, nh), 1)
			w, h = nw, nh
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
			l := newImageEncoder()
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
	const formatARGB8888 = 0
	// 3 source pixels into 2: output 0 covers source [0, 1.5), output 1
	// covers [1.5, 3). Values 0, 90, 180 give 30 and 150.
	l := newImageEncoder()
	l.frame.Resize(3, 1, 3*4, formatXRGB8888)
	for x, v := range []byte{0, 90, 180} {
		copy(l.frame.Pix[x*4:], []byte{v, v, v, 0})
	}
	l.scaleFrame(2, 1)
	require.Equal(t, []byte{30, 30, 30, 0xff, 150, 150, 150, 0xff}, l.img.Pix)

	// Same ratio, same size: the identity keeps every pixel.
	l.scaleFrame(3, 1)
	require.Equal(t, []byte{0, 0, 0, 0xff, 90, 90, 90, 0xff, 180, 180, 180, 0xff}, l.img.Pix)

	// Premultiplied argb averages color and alpha alike: a transparent pixel
	// (0,0,0,0) next to an opaque one stays premultiplied (color ≤ alpha).
	l.frame.Resize(3, 1, 3*4, formatARGB8888)
	copy(l.frame.Pix, []byte{0, 0, 0, 0, 60, 120, 240, 240, 30, 60, 120, 120})
	l.scaleFrame(2, 1)
	// Output 0: (0·1 + p1·0.5)/1.5; output 1: (p1·0.5 + p2·1)/1.5.
	require.Equal(t, []byte{80, 40, 20, 80, 160, 80, 40, 160}, l.img.Pix)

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

func TestScaleFrameUnevenRatioEdges(t *testing.T) {
	// 5x5 into 3x3, ratio 5/3 on both axes. Column x is blue 50x, row y is
	// green 50y. Output weights: [0.6 0.4], [0.2 0.6 0.2], [0.4 0.6], so
	// 0,50,100,150,200 → 20, 100, 180, including the last row and column.
	for _, stride := range []int{5 * 4, 5*4 + 12} {
		t.Run(fmt.Sprintf("stride %d", stride), func(t *testing.T) {
			l := newImageEncoder()
			l.frame.Resize(5, 5, stride, formatXRGB8888)
			for i := range l.frame.Pix {
				l.frame.Pix[i] = 0xee // padding must never be read
			}
			for y := range 5 {
				for x := range 5 {
					copy(l.frame.Pix[y*stride+x*4:], []byte{byte(50 * x), byte(50 * y), 7, 0})
				}
			}
			l.scaleFrame(3, 3)
			want := []byte{20, 100, 180}
			for y := range 3 {
				for x := range 3 {
					o := y*l.img.Stride + x*4
					require.Equal(t, []byte{7, want[y], want[x], 0xff}, l.img.Pix[o:o+4], "pixel %d,%d", x, y)
				}
			}
		})
	}
}
