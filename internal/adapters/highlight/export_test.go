package highlight

import (
	"context"

	"bnema.dev/neferclient"
	"bnema.dev/nefergui"

	"bnema.dev/nefervox/internal/domain"
)

// WorkerDriver drives the worker the way run does, for the external tests
// that use the generated LayerHost and Layer mocks.
type WorkerDriver struct{ w *worker }

func NewWorkerDriver(ctx context.Context, host LayerHost) *WorkerDriver {
	return &WorkerDriver{&worker{ctx: ctx, dial: func(context.Context) (LayerHost, error) { return host, nil }}}
}

// Show and Clear apply a request as run does on its arrival.
func (d *WorkerDriver) Show(ctx context.Context, h domain.Highlight) error {
	return d.w.apply(request{ctx: ctx, region: &h})
}
func (d *WorkerDriver) Clear(ctx context.Context) error { return d.w.apply(request{ctx: ctx}) }

// Step runs what run does after every event.
func (d *WorkerDriver) Step() error { return d.w.step() }

// Shown is the surface showing the highlight, nil without one.
func (d *WorkerDriver) Shown() Layer   { return d.w.s }
func (d *WorkerDriver) Measured() bool { return d.w.measured }

// StartWith starts a Highlighter on the host dial returns.
func StartWith(dial func(context.Context) (LayerHost, error)) *Highlighter { return start(dial) }

// LayerFor is the layer config of h with a label of w x lh.
func LayerFor(h domain.Highlight, w, lh int) neferclient.LayerConfig {
	cfg, _ := plan(h, w, lh)
	return cfg
}

// LabelSize measures label with r, or estimates it when r is nil.
func LabelSize(r *nefergui.Renderer, label string) (int, int) { return labelSize(r, label) }
