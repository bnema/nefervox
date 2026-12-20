package gui

import (
	"image"
	"image/color"
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestBubbleIconRaster(t *testing.T) {
	ink := color.NRGBA{R: 220, G: 235, B: 255, A: 255}
	for _, tc := range []struct {
		name string
		icon bubbleIcon
		size int
	}{
		{"copy 1x", iconCopy, 16},
		{"check 1x", iconCheck, 16},
		{"copy 2x", iconCopy, 32},
		{"check 2x", iconCheck, 32},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cache := make(iconCache)
			img := cache.get(tc.icon, tc.size, ink)
			assert.Same(t, img, cache.get(tc.icon, tc.size, ink))
			assert.Equal(t, image.Rect(0, 0, tc.size, tc.size), img.Bounds())
			assert.Equal(t, img.Pix, rasterBubbleIcon(iconKey{tc.icon, tc.size, ink}).Pix)
			var opaque, clear bool
			for p := 3; p < len(img.Pix); p += 4 {
				opaque = opaque || img.Pix[p] == 255
				clear = clear || img.Pix[p] == 0
			}
			assert.True(t, opaque, "stroke is painted")
			assert.True(t, clear, "background remains transparent")
			assert.Zero(t, img.RGBAAt(0, 0).A)
			assert.NotEqual(t, img.Pix, cache.get(tc.icon, tc.size, color.NRGBA{A: 255}).Pix)
		})
	}
	assert.NotEqual(t, rasterBubbleIcon(iconKey{iconCopy, 16, ink}).Pix, rasterBubbleIcon(iconKey{iconCheck, 16, ink}).Pix)
}
