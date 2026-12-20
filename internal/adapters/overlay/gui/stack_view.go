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

const iconCSS = "width:16px;height:16px;flex-shrink:0;margin-top:2.5px"

func cardCSS(kind bubbleKind, alpha float64) string {
	color := kind.borderColor()
	if color == "" {
		color = "rgba(255,255,255,0.5)"
	}
	return fmt.Sprintf(cssBubble, bubbleMaxW, alpha) + fmt.Sprintf(";border:%dpx solid %s", bubbleBorder, color)
}

func cardContents(col nefergui.Node, msg bubbleMessage, alpha float64) nefergui.Node {
	row := col.Row(nefergui.Inline("align-items:flex-start;gap:8px"))
	text := row.Column(nefergui.Inline("min-width:0;flex-grow:1;flex-shrink:1"))
	if title := msg.title(); title != "" {
		text.Text(title, nefergui.Inline(fmt.Sprintf("color:%s;font-size:12px;font-weight:700;line-height:1.4;opacity:%.2f", msg.kind.borderColor(), alpha)))
	}
	text.Text(msg.text, nefergui.Inline(fmt.Sprintf(cssMessage, alpha)))
	return row
}

func measureCard(r *nefergui.Renderer, msg bubbleMessage) (bubbleBox, error) {
	w, h, err := r.Measure(&msg, func(f *nefergui.Frame, msg *bubbleMessage) {
		cardContents(f.Root(nefergui.Inline(cardCSS(msg.kind, 1))), *msg, 1).Box(nefergui.Inline(iconCSS))
	}, bubbleMaxW)
	return bubbleBox{int32(math.Ceil(w)), int32(math.Ceil(h))}, err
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
		p := min(1, max(0, float64(now.Sub(e.enteredAt))/float64(bubbleIn)))
		progress := 1 - (1-p)*(1-p)
		y := math.Round(offset - bubbleSlide*(1-progress))
		if !m.top {
			y = h - y - float64(box.h)
		}
		alpha := m.stack.opacity(e, now) * progress
		if alpha <= 0 {
			continue
		}
		key := fmt.Sprintf("bubble-%d", e.id)
		col := root.Column(nefergui.Key(key), nefergui.Inline(cardCSS(e.message.kind, alpha))).Rect(x, y, float64(box.w), float64(box.h))
		row := cardContents(col, e.message, alpha)
		pixelSize := int(math.Ceil(iconSize * max(1, scale)))
		row.Image(l.icons.get(e.icon(now), pixelSize, color.NRGBA{R: 255, G: 255, B: 255, A: 255}), nefergui.Key(copyKey(e.id)), nefergui.Inline(iconCSS+fmt.Sprintf(";opacity:%.2f", alpha)))
		x0, y0 := max(0, int32(x)), max(0, int32(y))
		x1, y1 := min(int32(w), int32(x)+box.w), min(int32(h), int32(y)+box.h)
		if x1 > x0 && y1 > y0 {
			rects = append(rects, nefergui.Rect{X: x0, Y: y0, Width: x1 - x0, Height: y1 - y0})
		}
	}
	_ = f.SetInputRects(rects) // clipped rectangles have positive dimensions
}
