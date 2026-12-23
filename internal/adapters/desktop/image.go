package desktop

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"image"
	"image/png"
	"math"

	"bnema.dev/libnefer/wayland/capture"

	"bnema.dev/nefervox/internal/domain"
)

// Look image limits. Vision models downscale larger images before reading
// them (Anthropic: long edge over 1568 px or more than ~1.15 megapixels;
// OpenAI scales to similar sizes), so sending more only costs bytes, and
// sending less loses detail the model could have used.
const (
	maxImageEdge   = 1568      // longest image side, pixels
	maxImagePixels = 1_150_000 // image area, pixels
	maxImageBytes  = 1 << 20   // encoded PNG size
	shrinkStep     = 0.85      // scale applied while the PNG is too large
)

// imageEncoder owns the reusable frame and PNG encoding buffers.
type imageEncoder struct {
	frame capture.Frame
	img   image.RGBA
	buf   bytes.Buffer
	enc   png.Encoder
	xs    resampleAxis
	ys    resampleAxis
	acc   []float32
}

// encoderBuffers keeps one PNG encoder buffer set for reuse across looks.
type encoderBuffers struct{ b *png.EncoderBuffer }

func (p *encoderBuffers) Get() *png.EncoderBuffer  { return p.b }
func (p *encoderBuffers) Put(b *png.EncoderBuffer) { p.b = b }

func newImageEncoder() imageEncoder {
	return imageEncoder{enc: png.Encoder{CompressionLevel: png.BestSpeed, BufferPool: &encoderBuffers{}}}
}

// targetSize is the largest image size, never above the frame size, that fits
// maxImageEdge and maxImagePixels with the frame's aspect ratio.
func targetSize(w, h int) (int, int) {
	edge := float64(maxImageEdge) / float64(max(w, h))
	s := min(1, edge, math.Sqrt(float64(maxImagePixels)/(float64(w)*float64(h))))
	tw, th := scaledSize(w, h, s)
	if s == edge && s < 1 { // the edge binds: rounding must not lose a pixel
		if w >= h {
			tw = maxImageEdge
		} else {
			th = maxImageEdge
		}
	}
	for tw*th > maxImagePixels { // float rounding at the pixel budget
		if tw >= th {
			tw--
		} else {
			th--
		}
	}
	return tw, th
}

// scaledSize is w×h scaled by s, rounded down and at least 1×1.
func scaledSize(w, h int, s float64) (int, int) {
	return max(1, int(float64(w)*s)), max(1, int(float64(h)*s))
}

// encodeFrame downsizes a nonempty frame to the image and PNG byte limits.
func (l *imageEncoder) encodeFrame() (int, int, []byte, error) {
	w, h := targetSize(l.frame.Width, l.frame.Height)
	for {
		l.scaleFrame(w, h)
		l.buf.Reset()
		if err := l.enc.Encode(&l.buf, &l.img); err != nil {
			return 0, 0, nil, err
		}
		if l.buf.Len() <= maxImageBytes || (w == 1 && h == 1) {
			return w, h, bytes.Clone(l.buf.Bytes()), nil
		}
		// Each side above 1 strictly shrinks, so the loop reaches 1x1.
		w, h = scaledSize(w, h, shrinkStep)
	}
}

func captureErrorFor(ctx context.Context, err error, subject string) error {
	switch {
	case ctx.Err() != nil && errors.Is(err, ctx.Err()):
		return err
	case errors.Is(err, capture.ErrGone):
		return domain.ErrStaleTarget
	case errors.Is(err, capture.ErrDenied):
		return fmt.Errorf("%w: capture not allowed: add nefervox to /etc/neferwl/capture-allow", domain.ErrActionFailed)
	case errors.Is(err, capture.ErrUnsupported):
		return fmt.Errorf("%w: %s capture is not supported by the compositor", domain.ErrActionFailed, subject)
	default:
		return fmt.Errorf("%w: %s capture failed: %v", domain.ErrActionFailed, subject, err)
	}
}

// set computes the area-average weights that shrink src pixels
// to dst pixels (dst <= src) along one axis. Output pixel i covers source
// interval [i·src/dst, (i+1)·src/dst); each source pixel weighs the length
// of its overlap with it, normalized so the weights of one output pixel sum
// to 1.
func (r *resampleAxis) set(src, dst int) {
	r.spans = r.spans[:0]
	r.weights = r.weights[:0]
	ratio := float64(src) / float64(dst)
	for i := range dst {
		a, b := float64(i)*ratio, min(float64(i+1)*ratio, float64(src))
		lo, hi := int(a), min(int(math.Ceil(b)), src)
		off := len(r.weights)
		for j := lo; j < hi; j++ {
			r.weights = append(r.weights, float32((min(float64(j+1), b)-max(float64(j), a))/ratio))
		}
		r.spans = append(r.spans, resampleSpan{lo: lo, off: off, n: hi - lo})
	}
}

// resampleAxis holds one axis's area-average weights, reused across looks.
type resampleAxis struct {
	spans   []resampleSpan
	weights []float32
}

// resampleSpan is the source pixels lo..lo+n-1 of one output pixel, weighted
// by weights[off:off+n].
type resampleSpan struct{ lo, off, n int }

// scaleFrame writes the frame into l.img resized to w×h (at most the frame
// size) by area averaging, which handles any ratio without aliasing.
// The frame is little-endian argb8888 or xrgb8888 (bytes B, G, R, A).
func (l *imageEncoder) scaleFrame(w, h int) {
	n := w * h * 4
	if cap(l.img.Pix) < n {
		l.img.Pix = make([]byte, n)
	}
	l.img.Pix, l.img.Stride, l.img.Rect = l.img.Pix[:n], w*4, image.Rect(0, 0, w, h)
	f := &l.frame
	opaque := f.Format == 1 // WL_SHM_FORMAT_XRGB8888
	l.xs.set(f.Width, w)
	l.ys.set(f.Height, h)
	if cap(l.acc) < w*4 {
		l.acc = make([]float32, w*4)
	}
	acc := l.acc[:w*4]
	for y, ys := range l.ys.spans {
		clear(acc)
		for k := range ys.n {
			wy := l.ys.weights[ys.off+k]
			row := f.Pix[(ys.lo+k)*f.Stride:]
			for x, xs := range l.xs.spans {
				var r, g, b, a float32
				for j := range xs.n {
					wx := l.xs.weights[xs.off+j]
					px := row[(xs.lo+j)*4 : (xs.lo+j)*4+4]
					b += wx * float32(px[0])
					g += wx * float32(px[1])
					r += wx * float32(px[2])
					if !opaque {
						a += wx * float32(px[3])
					}
				}
				o := acc[x*4 : x*4+4]
				o[0] += wy * r
				o[1] += wy * g
				o[2] += wy * b
				o[3] += wy * a
			}
		}
		out := l.img.Pix[y*l.img.Stride : y*l.img.Stride+w*4]
		for i, v := range acc {
			out[i] = channel(v)
		}
		if opaque {
			for i := 3; i < len(out); i += 4 {
				out[i] = 0xff
			}
		}
	}
}

// channel rounds an averaged channel value to a byte.
func channel(v float32) byte {
	return byte(min(max(v+0.5, 0), 255))
}
