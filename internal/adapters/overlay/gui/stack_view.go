package gui

import (
	"fmt"
	"image/color"
	"math"
	"time"

	"bnema.dev/nefergui"
)

const stackGap = 8
const iconSize = 16

type bubbleBox struct{ w, h int32 }

type stackLayout struct {
	boxes map[uint64]bubbleBox
	icons iconCache
}

func (l *stackLayout) view(f *nefergui.Frame, m *model, now time.Time, scale float64) {
	w, h := f.Size()
	root := f.Root().Stack(nefergui.Inline("width:100%;height:100%"))
	rects := make([]nefergui.Rect, 0, len(m.stack.entries))
	offsets := [stackLimit + 1]float64{stackGap}
	for i, e := range m.stack.entries {
		offsets[i+1] = offsets[i] + float64(l.boxes[e.id].h) + stackGap
	}
	for i := len(m.stack.entries) - 1; i >= 0; i-- {
		e := m.stack.entries[i]
		box := l.boxes[e.id]
		if box.h == 0 {
			continue
		}
		slot := e.slot(now)
		j := int(slot)
		offset := offsets[j] + (slot-float64(j))*(offsets[j+1]-offsets[j])
		x := math.Floor((w - float64(box.w)) / 2)
		y := math.Round(offset)
		if !m.top {
			y = h - y - float64(box.h)
		}
		alpha := m.stack.opacity(e, now)
		if i == 0 {
			p := min(1, max(0, float64(now.Sub(e.slideAt))/float64(bubbleIn)))
			alpha *= 1 - (1-p)*(1-p)
		}
		if alpha <= 0 {
			continue
		}
		key := fmt.Sprintf("bubble-%d", e.id)
		css := fmt.Sprintf(cssBubble, bubbleMaxW, alpha)
		if ink := e.message.kind.borderColor(); ink != "" {
			css += fmt.Sprintf(";border:%dpx solid %s", bubbleBorder, ink)
		}
		col := root.Column(nefergui.Key(key), nefergui.Inline(css)).Rect(x, y, float64(box.w), float64(box.h))
		col.Text(e.message.text, nefergui.Inline(fmt.Sprintf(cssMessage, alpha)))
		row := col.Row(nefergui.Inline("justify-content:flex-end;height:20px"))
		pixelSize := int(math.Ceil(iconSize * max(1, scale)))
		row.Image(l.icons.get(e.icon(now), pixelSize, color.NRGBA{R: 255, G: 255, B: 255, A: 255}), nefergui.Key(copyKey(e.id)), nefergui.Inline(fmt.Sprintf("width:16px;height:16px;opacity:%.2f", alpha)))
		x0, y0 := max(0, int32(x)), max(0, int32(y))
		x1, y1 := min(int32(w), int32(x)+box.w), min(int32(h), int32(y)+box.h)
		if x1 > x0 && y1 > y0 {
			rects = append(rects, nefergui.Rect{X: x0, Y: y0, Width: x1 - x0, Height: y1 - y0})
		}
	}
	_ = f.SetInputRects(rects) // clipped rectangles have positive dimensions
}
