package gui

import (
	"fmt"
	"math"
	"strings"
	"time"

	"bnema.dev/nefergui"

	"bnema.dev/nefervox/internal/domain"
)

// bars is the waveform width, as in Handy's overlay.
const bars = 9

// Element keys, spelled out once: the view runs every frame.
var (
	barKeys  = [bars]string{"bar0", "bar1", "bar2", "bar3", "bar4", "bar5", "bar6", "bar7", "bar8"}
	tdotKeys = [3]string{"tdot0", "tdot1", "tdot2"}
)

// model is the overlay state. Owned by the run goroutine.
type model struct {
	v       domain.View
	since   time.Time // when the phase started
	levels  [bars]float64
	sampled time.Time
	top     bool // the overlay sits at the top edge: the bubble goes below the pill
	// bubbleAt is when the bubble surface could first draw; zero until then.
	// Its slide and fade run from there.
	bubbleAt time.Time
}

func newModel(top bool) *model { return &model{top: top} }

func (m *model) set(v domain.View, now time.Time) {
	if v.Phase != m.v.Phase {
		m.since = now
		m.levels = [bars]float64{}
	}
	m.v = v
}

// animate samples the level and reports whether the view changes over time.
func (m *model) animate(now time.Time) bool {
	switch m.v.Phase {
	case domain.PhaseRecording:
		if m.v.Level != nil && now.Sub(m.sampled) >= sample {
			m.sampled = now
			copy(m.levels[:], m.levels[1:])
			// Smooth the newest bar with its neighbour, like Handy's 0.7/0.3.
			l := m.v.Level()
			m.levels[bars-1] = 0.3*m.levels[bars-2] + 0.7*l
		}
		return true
	case domain.PhaseTranscribing, domain.PhaseWorking:
		return true
	}
	// Done is still: only the bubble moves, see bubbleFading.
	return false
}

// bubbleFading reports whether the bubble's slide, once started, still
// moves. One frame past the end settles it in its final place.
func (m *model) bubbleFading(now time.Time) bool {
	return m.summary() != "" && !m.bubbleAt.IsZero() && now.Sub(m.bubbleAt) < bubbleIn+tick
}

// summary is the text of the bubble, or "" when there is none.
func (m *model) summary() string {
	if m.v.Phase != domain.PhaseDone {
		return ""
	}
	return bubbleText(m.v.Message)
}

const (
	cssRoot = "display:flex;flex-direction:column;align-items:center;justify-content:center;width:100%;height:100%"
	cssPill = "display:flex;flex-direction:row;align-items:center;gap:10px;height:40px;padding:0 16px;" +
		"border-radius:20px;background-color:rgba(18,18,20,0.92);border:2px solid #ffffff;" +
		"color:#f2f2f2;font-size:14px;box-shadow:0 8px 28px rgba(0,0,0,0.75)"
	cssWave  = "display:flex;flex-direction:row;align-items:center;gap:3px;height:22px"
	cssTime  = "color:rgba(242,242,242,0.7);font-size:13px;width:34px;text-align:right"
	cssLabel = "color:#f2f2f2"
	cssMode  = "color:#f2f2f2;font-size:13px;font-weight:600;width:64px"
	cssError = "color:#ff8a80"

	// The summary bubble: opaque black, no border, white text. It
	// shrink-wraps short text and wraps longer text at bubbleMaxW.
	cssBubble = "box-sizing:border-box;max-width:%dpx;padding:12px 16px;border-radius:14px;" +
		"background-color:#000000;opacity:%.2f"
	cssSummary = "color:#ffffff;font-size:15px;line-height:1.4;opacity:%.2f"
	// The tail is a CSS border triangle pointing at the pill.
	cssTail = "width:0;height:0;border-left:8px solid transparent;border-right:8px solid transparent;" +
		"border-%s:8px solid #000000;opacity:%.2f"
	cssBubbleRoot = "display:flex;flex-direction:column;align-items:center;padding:%.1fpx 0 %.1fpx 0"
	// cssBubbleFill keeps the bubble against the pill side when the surface
	// is taller than the bubble (a size estimated without Measure).
	cssBubbleFill = ";box-sizing:border-box;width:100%%;height:100%%;justify-content:%s"
)

const (
	// bubbleMaxW is the widest bubble, in logical pixels; longer text wraps.
	bubbleMaxW = 560
	// bubbleSlide is how far the bubble rises from the pill while it fades
	// in; it then rests that far from the pill. The surface keeps the room.
	bubbleSlide = 8
	// bubbleIn is how long the bubble slides and fades in.
	bubbleIn = 180 * time.Millisecond
)

func cssDot(color string, alpha float64) string {
	return fmt.Sprintf("width:10px;height:10px;border-radius:5px;background-color:%s;opacity:%.2f", color, alpha)
}

func cssBar(h float64) string {
	return fmt.Sprintf("width:4px;height:%.0fpx;border-radius:2px;background-color:#f2f2f2", h)
}

// view draws the pill for the current phase.
func view(f *nefergui.Frame, m *model, now time.Time) {
	pill := f.Root(nefergui.Inline(cssRoot)).Row(nefergui.Key("pill"), nefergui.Inline(cssPill))
	t := now.Sub(m.since).Seconds()
	switch m.v.Phase {
	case domain.PhaseRecording:
		// A slow red pulse says "listening" even in silence.
		pill.Box(nefergui.Key("dot"), nefergui.Inline(cssDot("#ff4d4f", 0.65+0.35*math.Cos(t*math.Pi))))
		if label := modeLabel(m.v.Mode); label != "" {
			pill.Text(label, nefergui.Key("mode"), nefergui.Inline(cssMode))
		}
		wave := pill.Row(nefergui.Key("wave"), nefergui.Inline(cssWave))
		for i, l := range m.levels {
			wave.Box(nefergui.Key(barKeys[i]), nefergui.Inline(cssBar(3+math.Pow(l, 1.6)*19)))
		}
		el := int(now.Sub(m.v.Started).Seconds())
		pill.Text(fmt.Sprintf("%d:%02d", el/60, el%60), nefergui.Key("time"), nefergui.Inline(cssTime))
	case domain.PhaseTranscribing, domain.PhaseWorking:
		for i := range 3 {
			a := 0.35 + 0.65*math.Max(0, math.Sin(t*2*math.Pi-float64(i)*0.9))
			pill.Box(nefergui.Key(tdotKeys[i]), nefergui.Inline(cssDot("#f2f2f2", a)))
		}
		pill.Text(phaseLabel(m.v.Phase), nefergui.Key("label"), nefergui.Inline(cssLabel))
	case domain.PhaseDone:
		// A summary goes to the bubble: the pill just confirms.
		pill.Text("✓", nefergui.Key("label"), nefergui.Inline(cssLabel))
	case domain.PhaseConfirm:
		dot, label := confirmPill(m.v.Message)
		pill.Box(nefergui.Key("dot"), nefergui.Inline(dot))
		pill.Text(label, nefergui.Key("label"), nefergui.Inline(cssLabel))
	case domain.PhaseError:
		pill.Box(nefergui.Key("dot"), nefergui.Inline(cssDot("#ff8a80", 1)))
		pill.Text(oneLine(m.v.Message), nefergui.Key("label"), nefergui.Inline(cssError))
	default:
		pill.Text(" ", nefergui.Key("label"))
	}
}

func phaseLabel(phase domain.Phase) string {
	switch phase {
	case domain.PhaseTranscribing:
		return "Transcribing"
	case domain.PhaseWorking:
		return "Working"
	}
	return ""
}

func confirmPill(message string) (dot, label string) {
	return cssDot("#ffb300", 1), oneLine(message)
}

// bubbleView draws the summary bubble with its tail toward the pill. fill
// stretches the root over the surface; Measure takes the view without it, so
// the surface shrink-wraps the bubble.
func bubbleView(f *nefergui.Frame, m *model, now time.Time, fill bool) {
	p := 1.0
	if !m.bubbleAt.IsZero() {
		p = min(1, max(0, float64(now.Sub(m.bubbleAt))/float64(bubbleIn)))
	} else if fill {
		p = 0 // not drawn yet: start hidden
	}
	e := 1 - (1-p)*(1-p) // ease out
	// The bubble starts against the pill and rises away from it.
	near, far := bubbleSlide*e, bubbleSlide*(1-e)
	pt, pb, side, justify := far, near, "top", "flex-end"
	if m.top {
		pt, pb, side, justify = near, far, "bottom", "flex-start"
	}
	css := fmt.Sprintf(cssBubbleRoot, pt, pb)
	if fill {
		css += fmt.Sprintf(cssBubbleFill, justify)
	}
	root := f.Root(nefergui.Inline(css))
	tail := func() {
		root.Box(nefergui.Key("tail"), nefergui.Inline(fmt.Sprintf(cssTail, side, e)))
	}
	if m.top {
		tail()
	}
	root.Column(nefergui.Key("bubble"), nefergui.Inline(fmt.Sprintf(cssBubble, bubbleMaxW, e))).
		Text(m.summary(), nefergui.Key("summary"), nefergui.Inline(fmt.Sprintf(cssSummary, e)))
	if !m.top {
		tail()
	}
}

// bubbleText is the whole summary, never truncated: spaces are collapsed
// within each line, line breaks are kept and blank lines dropped.
func bubbleText(msg string) string {
	var b strings.Builder
	for line := range strings.Lines(msg) {
		if line = strings.Join(strings.Fields(line), " "); line == "" {
			continue
		}
		if b.Len() > 0 {
			b.WriteByte('\n')
		}
		b.WriteString(line)
	}
	return b.String()
}

// modeLabel is the pill label of a command mode; dictation has none.
func modeLabel(m domain.CommandMode) string {
	switch m {
	case domain.ModeDesktop:
		return "Desktop"
	case domain.ModeHeadless:
		return "Headless"
	}
	return ""
}

func oneLine(s string) string {
	s = strings.Join(strings.Fields(s), " ")
	if r := []rune(s); len(r) > 60 {
		s = string(r[:59]) + "…"
	}
	return s
}
