package highlight

import (
	"context"
	"errors"
	"fmt"

	"bnema.dev/nefergui"

	"bnema.dev/nefervox/internal/domain"
)

// worker is the state of the highlighter's goroutine: the connection, once
// dialed, and the surface showing the current highlight, if any.
type worker struct {
	ctx  context.Context // the worker's lifetime
	dial func(context.Context) (LayerHost, error)
	host LayerHost
	s    Layer
	// shown is the highlight on s; measured reports whether its label was
	// measured, or is estimated and waits for s's renderer.
	shown    domain.Highlight
	measured bool
}

// apply runs one Show (region set) or Clear request.
func (w *worker) apply(r request) error {
	if err := r.ctx.Err(); err != nil {
		return err
	}
	if r.region == nil {
		return w.clear()
	}
	if err := w.connect(r.ctx); err != nil {
		return err
	}
	if err := r.ctx.Err(); err != nil {
		return err
	}
	// The shown surface's renderer, once it has one, measures the label.
	var measure *nefergui.Renderer
	if w.s != nil {
		measure = w.s.Renderer()
	}
	lw, lh := labelSize(measure, r.region.Label)
	if err := w.open(*r.region, lw, lh, measure != nil); err != nil {
		// The shown highlight is stale: the caller asked for another.
		return errors.Join(err, w.clear())
	}
	if err := r.ctx.Err(); err != nil {
		return errors.Join(err, w.clear())
	}
	return nil
}

// connect dials the host on the first Show. Ending either the request or
// the worker cancels the dial.
func (w *worker) connect(ctx context.Context) error {
	if w.host != nil {
		return nil
	}
	dialCtx, cancel := context.WithCancel(ctx)
	stop := context.AfterFunc(w.ctx, cancel)
	defer cancel()
	defer stop()
	h, err := w.dial(dialCtx)
	if err != nil {
		return fmt.Errorf("highlight: connect: %w", err)
	}
	w.host = h
	return nil
}

// open shows region on a new surface with a lw x lh label, measured or
// estimated, then closes the previous surface. When the new surface cannot
// be opened the previous one stays and open fails.
func (w *worker) open(region domain.Highlight, lw, lh int, measured bool) error {
	cfg, m := plan(region, lw, lh)
	s, err := w.host.Open(cfg, func(f *nefergui.Frame) { view(f, &m) })
	if err != nil {
		return fmt.Errorf("highlight: surface: %w", err)
	}
	// A failure to close the previous surface is dropped: the new one is
	// shown, which is what the caller asked for, and the previous one is
	// no longer hosted either way.
	_ = w.clear()
	w.s, w.shown, w.measured = s, region, measured || region.Label == ""
	return nil
}

// clear closes the shown surface, if any.
func (w *worker) clear() error {
	if w.s == nil {
		return nil
	}
	err := w.s.Close()
	w.s = nil
	if err != nil {
		return fmt.Errorf("highlight: close surface: %w", err)
	}
	return nil
}

// remeasure replaces a surface sized by estimate with one sized by its
// label measured with the surface's renderer, before its first frame. It
// runs once per surface; it reports whether it replaced the surface. When
// the new surface cannot be opened the estimate stays.
func (w *worker) remeasure() bool {
	if w.measured {
		return false
	}
	r := w.s.Renderer()
	if r == nil {
		return false
	}
	w.measured = true
	ew, eh := labelSize(nil, w.shown.Label)
	mw, mh := labelSize(r, w.shown.Label)
	if mw == ew && mh == eh {
		return false // the estimate is the measure (or measuring failed)
	}
	// A failed open keeps the estimate surface, drawn as is.
	return w.open(w.shown, mw, mh, true) == nil
}

// step runs after every event: it drops a surface the compositor closed,
// remeasures an estimated one, and draws.
func (w *worker) step() error {
	if w.s == nil {
		return nil
	}
	if w.s.Closed() {
		// The compositor already removed the surface: a failure to
		// release it on our side is dropped, and the worker goes on.
		_ = w.clear()
		return nil
	}
	if w.remeasure() {
		return nil // the new surface draws once configured
	}
	if err := w.s.Draw(); err != nil {
		return fmt.Errorf("highlight: draw: %w", err)
	}
	return nil
}

// close closes the host, then frees the shown surface's renderer.
func (w *worker) close() error {
	var err error
	if w.host != nil {
		err = w.host.Close()
	}
	if w.s != nil {
		err = errors.Join(err, w.s.CloseAfterConn())
	}
	return err
}
