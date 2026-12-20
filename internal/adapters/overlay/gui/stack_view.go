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

func cardCSS(kind bubbleKind, alpha float64, maxWidth int32) string {
	color := kind.borderColor()
	if color == "" {
		color = "rgba(255,255,255,0.5)"
	}
	return fmt.Sprintf(cssBubble, maxWidth, alpha) + fmt.Sprintf(";border:%dpx solid %s", bubbleBorder, color)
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
		cardContents(f.Root(nefergui.Inline(cardCSS(msg.kind, 1, bubbleMaxW))), *msg, 1).Box(nefergui.Inline(iconCSS))
	}, bubbleMaxW)
	return bubbleBox{int32(math.Ceil(w)), int32(math.Ceil(h))}, err
}

func closeKey(id uint64) string { return fmt.Sprintf("close-%d", id) }

func reportContents(col nefergui.Node, e stackEntry, pixelSize int, icons iconCache, alpha float64, now time.Time) {
	row := col.Row(nefergui.Inline("height:100%;min-height:0;align-items:flex-start;gap:8px"))
	body := row.Scroll(nefergui.Key("report-body"), nefergui.Inline("height:100%;min-width:0;flex-grow:1;flex-shrink:1;overflow-y:auto"))
	reportBlocks(body, e.blocks, alpha)
	ink := color.NRGBA{R: 255, G: 255, B: 255, A: 255}
	style := nefergui.Inline(iconCSS + fmt.Sprintf(";opacity:%.2f", alpha))
	row.Image(icons.get(e.icon(now), pixelSize, ink), nefergui.Key(copyKey(e.id)), style)
	row.Image(icons.get(iconClose, pixelSize, ink), nefergui.Key(closeKey(e.id)), style)
}

// reportBlocks draws a report's Markdown blocks, one node per line.
func reportBlocks(body nefergui.Node, blocks []mdBlock, alpha float64) {
	base := fmt.Sprintf(cssMessage, alpha)
	h1 := base + ";font-size:19px;font-weight:700;margin-bottom:2px"
	h2 := base + ";font-size:17px;font-weight:700;margin-bottom:2px"
	text := base + ";color:rgba(255,255,255,0.88)"
	item := text + ";padding-left:14px"
	for _, b := range blocks {
		switch b.kind {
		case mdHeading1:
			body.Heading(b.text, nefergui.Level(1), nefergui.Inline(h1))
		case mdHeading2:
			body.Heading(b.text, nefergui.Level(2), nefergui.Inline(h2))
		case mdBlank:
			body.Box(nefergui.Inline("height:8px;flex-shrink:0"))
		case mdBullet, mdNumbered:
			body.Spans(b.text, b.spans, nefergui.Inline(item))
		default:
			body.Spans(b.text, b.spans, nefergui.Inline(text))
		}
	}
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
		maxWidth := int32(bubbleMaxW)
		if e.message.kind == bubbleReport {
			maxWidth = box.w
		}
		col := root.Column(nefergui.Key(key), nefergui.Inline(cardCSS(e.message.kind, alpha, maxWidth))).Rect(x, y, float64(box.w), float64(box.h))
		pixelSize := int(math.Ceil(iconSize * max(1, scale)))
		if e.message.kind == bubbleReport {
			reportContents(col, e, pixelSize, l.icons, alpha, now)
		} else {
			row := cardContents(col, e.message, alpha)
			row.Image(l.icons.get(e.icon(now), pixelSize, color.NRGBA{R: 255, G: 255, B: 255, A: 255}), nefergui.Key(copyKey(e.id)), nefergui.Inline(iconCSS+fmt.Sprintf(";opacity:%.2f", alpha)))
		}
		x0, y0 := max(0, int32(x)), max(0, int32(y))
		x1, y1 := min(int32(w), int32(x)+box.w), min(int32(h), int32(y)+box.h)
		if x1 > x0 && y1 > y0 {
			rects = append(rects, nefergui.Rect{X: x0, Y: y0, Width: x1 - x0, Height: y1 - y0})
		}
	}
	_ = f.SetInputRects(rects) // clipped rectangles have positive dimensions
}
