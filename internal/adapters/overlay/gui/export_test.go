package gui

import (
	"time"

	"bnema.dev/neferclient"
	"bnema.dev/zerowrap"

	"bnema.dev/nefervox/internal/domain"
)

// BubbleDriver drives the bubble the way run does, for the external tests
// that use the generated BubbleHost and BubbleSurface mocks.
type BubbleDriver struct{ b *bubble }

// PillID is the pill's surface ID in a BubbleDriver.
const PillID neferclient.SurfaceID = 1

func NewBubbleDriver(host BubbleHost, log zerowrap.Logger) *BubbleDriver {
	return &BubbleDriver{&bubble{host: host, w: &owner{id: PillID}, m: newModel(false), log: log}}
}

// Show sets the view and syncs the bubble, sized by the estimate.
func (d *BubbleDriver) Show(v domain.View, now time.Time) {
	d.b.m.set(v, now)
	if v.Report {
		w, h := reportCaps(nil)
		d.b.reportBox = bubbleBox{w, h}
	}
	d.b.sync(nil, now)
}

func (d *BubbleDriver) Draw(_ time.Time)           { d.b.draw() }
func (d *BubbleDriver) Animate(now time.Time) bool { return d.b.nextFrame(now) == tick }
func (d *BubbleDriver) Closed(id neferclient.SurfaceID) {
	d.b.w.Closed(id)
}
func (d *BubbleDriver) Open() bool       { return d.b.s != nil }
func (d *BubbleDriver) PillClosed() bool { return d.b.w.closed }

const BubbleIn = bubbleIn

func (d *BubbleDriver) Advance(now time.Time) { d.b.sync(nil, now) }
