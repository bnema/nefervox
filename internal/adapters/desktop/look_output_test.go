package desktop

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"image/color"
	"image/png"
	"math"
	"testing"

	"bnema.dev/neferclient"
	"bnema.dev/neferclient/capture"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"

	"bnema.dev/nefervox/internal/domain"
)

func TestOutputLookSize(t *testing.T) {
	for _, tt := range []struct {
		name                   string
		fw, fh, iw, ih, lw, lh int
	}{
		{"native", 100, 50, 100, 50, 100, 50},
		{"edge limited HiDPI", 2000, 800, 1568, 627, 1000, 400},
		{"area limited", 2000, 2000, 1072, 1072, 2000, 2000},
	} {
		t.Run(tt.name, func(t *testing.T) {
			ctx := t.Context()
			c := newOutputCaptureDouble(t)
			c.EXPECT().Outputs(ctx).Return([]neferclient.Output{{Name: "DP-1", LogicalWidth: int32(tt.lw), LogicalHeight: int32(tt.lh)}}, nil).Once()
			c.EXPECT().Capture(ctx, "DP-1", mock.Anything).Run(func(_ context.Context, _ string, f *capture.Frame) {
				f.Resize(tt.fw, tt.fh, tt.fw*4, formatXRGB8888)
			}).Return(nil).Once()
			l := newOutputLooker(c)
			_, ok := l.last()
			require.False(t, ok)
			got, err := l.look(ctx, "DP-1")
			require.NoError(t, err)
			require.Equal(t, fmt.Sprintf("image of screen DP-1 attached (%dx%d px)", tt.iw, tt.ih), got.Text)
			cfg, err := png.DecodeConfig(bytes.NewReader(got.Image))
			require.NoError(t, err)
			require.Equal(t, tt.iw, cfg.Width)
			require.Equal(t, tt.ih, cfg.Height)
			require.LessOrEqual(t, len(got.Image), maxImageBytes)
			last, ok := l.last()
			require.True(t, ok)
			require.Equal(t, lastLook{"DP-1", tt.fw, tt.fh, tt.iw, tt.ih, tt.lw, tt.lh}, last)
			r, ok := l.toLogical(tt.iw/2, 0, tt.iw/2, tt.ih)
			require.True(t, ok)
			require.Equal(t, domain.Rect{X: tt.lw / 2, W: tt.lw / 2, H: tt.lh}, r)
		})
	}
}

func TestOutputLookLogicalArea(t *testing.T) {
	for _, tt := range []struct {
		name     string
		in, want domain.Rect
		ok       bool
	}{
		{"fractional edges", domain.Rect{X: 1, Y: 1, W: 2, H: 2}, domain.Rect{W: 2, H: 2}, true},
		{"clipped", domain.Rect{X: -5, Y: 98, W: 205, H: 20}, domain.Rect{Y: 49, W: 100, H: 1}, true},
		{"overflow clips", domain.Rect{X: 1, Y: 1, W: math.MaxInt, H: math.MaxInt}, domain.Rect{W: 100, H: 50}, true},
		{"outside", domain.Rect{X: 200, W: 1, H: 1}, domain.Rect{}, false},
		{"entirely negative", domain.Rect{X: -10, W: 10, H: 1}, domain.Rect{}, false},
		{"empty", domain.Rect{W: 2}, domain.Rect{}, false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			l := &outputLooker{previous: lastLook{output: "DP-1", frameW: 400, frameH: 200, imageW: 200, imageH: 100, logicalW: 100, logicalH: 50}}
			got, ok := l.toLogical(tt.in.X, tt.in.Y, tt.in.W, tt.in.H)
			require.Equal(t, tt.ok, ok)
			require.Equal(t, tt.want, got)
		})
	}
}

func TestOutputLookErrors(t *testing.T) {
	for _, tt := range []struct {
		name                      string
		listErr, captureErr, want error
		missing                   bool
		message                   string
		width, height             int
	}{
		{name: "unknown", missing: true, want: domain.ErrStaleTarget},
		{name: "gone during capture", captureErr: capture.ErrGone, want: domain.ErrStaleTarget},
		{name: "denied", captureErr: capture.ErrDenied, want: domain.ErrActionFailed, message: "capture not allowed"},
		{name: "unsupported", captureErr: capture.ErrUnsupported, want: domain.ErrActionFailed, message: "screen capture is not supported"},
		{name: "transport", listErr: errors.New("read failed"), want: domain.ErrActionFailed, message: "read failed"},
		{name: "canceled", listErr: context.Canceled, want: context.Canceled},
		{name: "empty", want: domain.ErrActionFailed, message: "empty screen image"},
		{name: "rotated", width: 50, height: 100, want: domain.ErrActionFailed, message: "rotated screens are not supported"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			if tt.listErr == context.Canceled {
				cancel()
			}
			c := newOutputCaptureDouble(t)
			var outputs []neferclient.Output
			if !tt.missing && tt.listErr == nil {
				outputs = []neferclient.Output{{Name: "DP-1", LogicalWidth: 100, LogicalHeight: 50}}
			}
			c.EXPECT().Outputs(ctx).Return(outputs, tt.listErr).Once()
			if len(outputs) != 0 {
				c.EXPECT().Capture(ctx, "DP-1", mock.Anything).Run(func(_ context.Context, _ string, f *capture.Frame) {
					f.Resize(tt.width, tt.height, tt.width*4, formatXRGB8888)
				}).Return(tt.captureErr).Once()
			}
			l := newOutputLooker(c)
			_, err := l.look(ctx, "DP-1")
			require.ErrorIs(t, err, tt.want)
			if tt.message != "" {
				require.ErrorContains(t, err, tt.message)
			}
			_, ok := l.last()
			require.False(t, ok)
		})
	}
}

func TestRotated(t *testing.T) {
	for _, tt := range []struct {
		name           string
		fw, fh, lw, lh int
		want           bool
	}{
		{"landscape", 3840, 2160, 1920, 1080, false},
		{"portrait", 1080, 1920, 1080, 1920, false},
		{"turned to portrait", 1920, 1080, 1080, 1920, true},
		{"turned to landscape", 1080, 1920, 1920, 1080, true},
		{"square", 1000, 1000, 1000, 1000, false},
		{"square frame", 1000, 1000, 1920, 1080, false},
		{"unknown logical size", 1920, 1080, 0, 0, false},
	} {
		t.Run(tt.name, func(t *testing.T) { require.Equal(t, tt.want, rotated(tt.fw, tt.fh, tt.lw, tt.lh)) })
	}
}

func TestOutputZoom(t *testing.T) {
	for _, tc := range []struct {
		name, output string
		look         bool
		area, native domain.Rect
		wantErr      string
	}{
		{"round outward", "DP-1", true, domain.Rect{X: 1, Y: 1, W: 1, H: 1}, domain.Rect{X: 2, Y: 2, W: 3, H: 3}, ""},
		{"clamp to frame", "DP-1", true, domain.Rect{X: 3, Y: 2, W: 8, H: 9}, domain.Rect{X: 7, Y: 4, W: 3, H: 3}, ""},
		{"outside image", "DP-1", true, domain.Rect{X: 4, W: 1, H: 1}, domain.Rect{}, "area is outside the image"},
		{"no look", "DP-1", false, domain.Rect{W: 1, H: 1}, domain.Rect{}, "look first"},
		{"different output", "DP-2", true, domain.Rect{W: 1, H: 1}, domain.Rect{}, "look first"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			// No capture provider: zoom must only use the native pixels retained by look.
			l := newOutputLooker(nil)
			pixel := func(x, y int) color.RGBA { return color.RGBA{R: uint8(x), G: uint8(y), B: 17, A: 255} }
			if tc.look {
				l.previous = lastLook{output: "DP-1", frameW: 10, frameH: 7, imageW: 4, imageH: 3}
				l.frameValid = true
				l.frame.Resize(10, 7, 48, formatXRGB8888)
				for y := range l.frame.Height {
					for x := range l.frame.Width {
						i := y*l.frame.Stride + x*4
						c := pixel(x, y)
						copy(l.frame.Pix[i:], []byte{c.B, c.G, c.R, 0})
					}
				}
			}
			previous, frame := l.previous, l.frame
			pixels := bytes.Clone(frame.Pix)
			got, err := l.zoom(tc.output, &tc.area)
			require.Equal(t, previous, l.previous)
			frame.Pix = pixels
			require.Equal(t, frame, l.frame)
			if tc.wantErr != "" {
				require.ErrorIs(t, err, domain.ErrActionFailed)
				require.ErrorContains(t, err, tc.wantErr)
				return
			}
			require.NoError(t, err)
			require.Equal(t, domain.ImageZoom, got.ImageRole)
			want := tc.native
			area := tc.area
			require.Equal(t, fmt.Sprintf("zoom of %d,%d,%d,%d from the latest look (%d×%d px); coordinates in this image are not valid for click, scroll or highlight",
				area.X, area.Y, area.W, area.H, want.W, want.H), got.Text)
			img, err := png.Decode(bytes.NewReader(got.Image))
			require.NoError(t, err)
			require.Equal(t, want.W, img.Bounds().Dx())
			require.Equal(t, want.H, img.Bounds().Dy())
			for y := range want.H {
				for x := range want.W {
					require.Equal(t, pixel(want.X+x, want.Y+y), color.RGBAModel.Convert(img.At(x, y)))
				}
			}
		})
	}
}
