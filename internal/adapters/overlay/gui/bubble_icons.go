package gui

import (
	"image"
	"image/color"
	"math"

	"golang.org/x/image/vector"
)

// Geometry from Lucide's copy, check and x icons (https://lucide.dev/).
// See THIRD_PARTY_NOTICES for the ISC license.
type bubbleIcon uint8

const (
	iconCopy bubbleIcon = iota
	iconCheck
	iconClose
)

type iconPoint struct{ x, y float64 }

// iconCache belongs to the overlay's render goroutine. Images are immutable
// after creation so NeferGUI can reuse them by pointer identity.
type iconCache map[iconKey]*image.RGBA

type iconKey struct {
	icon bubbleIcon
	size int // physical pixels; callers multiply logical size by output scale
	ink  color.NRGBA
}

func (c iconCache) get(icon bubbleIcon, size int, ink color.NRGBA) *image.RGBA {
	key := iconKey{icon, size, ink}
	if img := c[key]; img != nil {
		return img
	}
	img := rasterBubbleIcon(key)
	c[key] = img
	return img
}

func rasterBubbleIcon(key iconKey) *image.RGBA {
	size := max(1, key.size)
	r := vector.NewRasterizer(size, size)
	scale := float64(size) / 24
	move := func(p iconPoint) { r.MoveTo(float32(p.x*scale), float32(p.y*scale)) }
	line := func(p iconPoint) { r.LineTo(float32(p.x*scale), float32(p.y*scale)) }
	// Stroke the centerline with positively wound quads and unit discs.
	// Filling them together avoids seams and gives round caps and joins.
	stroke := func(path []iconPoint) {
		for i, p := range path {
			const sides = 16
			move(iconPoint{p.x + 1, p.y})
			for j := 1; j < sides; j++ {
				sin, cos := math.Sincos(2 * math.Pi * float64(j) / sides)
				line(iconPoint{p.x + cos, p.y + sin})
			}
			r.ClosePath()
			if i == 0 {
				continue
			}
			q := path[i-1]
			dx, dy := p.x-q.x, p.y-q.y
			length := math.Hypot(dx, dy)
			if length == 0 {
				continue
			}
			nx, ny := dy/length, -dx/length
			move(iconPoint{q.x + nx, q.y + ny})
			line(iconPoint{p.x + nx, p.y + ny})
			line(iconPoint{p.x - nx, p.y - ny})
			line(iconPoint{q.x - nx, q.y - ny})
			r.ClosePath()
		}
	}
	switch key.icon {
	case iconClose:
		stroke([]iconPoint{{18, 6}, {6, 18}})
		stroke([]iconPoint{{6, 6}, {18, 18}})
	case iconCheck:
		stroke([]iconPoint{{20, 6}, {9, 17}, {4, 12}})
	default:
		// The SVG's radius-2 corners are quarter circles at this scale.
		front := []iconPoint{{10, 8}, {20, 8}}
		front = iconArc(front, 20, 10, -math.Pi/2)
		front = append(front, iconPoint{22, 20})
		front = iconArc(front, 20, 20, 0)
		front = append(front, iconPoint{10, 22})
		front = iconArc(front, 10, 20, math.Pi/2)
		front = append(front, iconPoint{8, 10})
		stroke(iconArc(front, 10, 10, math.Pi))

		back := iconArc([]iconPoint{{4, 16}}, 4, 14, math.Pi/2)
		back = append(back, iconPoint{2, 4})
		back = iconArc(back, 4, 4, math.Pi)
		back = append(back, iconPoint{14, 2})
		stroke(iconArc(back, 14, 4, -math.Pi/2))
	}
	img := image.NewRGBA(image.Rect(0, 0, size, size))
	r.Draw(img, img.Bounds(), image.NewUniform(key.ink), image.Point{})
	return img
}

// iconArc appends a clockwise quarter circle of radius 2, omitting its
// first point (already at the end of path).
func iconArc(path []iconPoint, x, y, start float64) []iconPoint {
	const segments = 8
	for i := 1; i <= segments; i++ {
		sin, cos := math.Sincos(start + math.Pi/2*float64(i)/segments)
		path = append(path, iconPoint{x + 2*cos, y + 2*sin})
	}
	return path
}
