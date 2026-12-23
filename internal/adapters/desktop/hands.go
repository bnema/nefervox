package desktop

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"time"

	"bnema.dev/go-wayland-bindings/client/virtualkeyboard"
	wlproto "bnema.dev/go-wayland-bindings/client/wayland"
	"bnema.dev/go-wayland-bindings/client/wlrvirtualpointer"
	"bnema.dev/libnefer/wayland"
	"bnema.dev/wlturbo/wl"

	"bnema.dev/nefervox/internal/domain"
)

type pointerDevice interface {
	MotionAbsolute(t, x, y, width, height uint32) error
	Button(t, button, state uint32) error
	Axis(t, axis uint32, value wl.Fixed) error
	AxisSource(source uint32) error
	AxisDiscrete(t, axis uint32, value wl.Fixed, discrete int32) error
	Frame() error
}

type screenPointer struct {
	global uint32
	device *wlrvirtualpointer.VirtualPointer
}

type hands struct {
	display  string
	mu       sync.Mutex
	closed   bool
	conn     *wayland.Conn
	seat     *wlproto.Seat
	manager  *wlrvirtualpointer.VirtualPointerManager
	pointers map[string]screenPointer
	keyboard *virtualkeyboard.VirtualKeyboard
	keys     keyboardState
}

var handsClock = time.Now()

func (h *hands) pointer(ctx context.Context, look lastLook, a domain.Action, validate func() error) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.closed {
		return context.Canceled
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := h.open(ctx); err != nil {
		return err
	}
	return h.run(ctx, func() error { return h.sendPointer(ctx, look, a, validate) })
}

// sendPointer runs under run: every write and roundtrip can be interrupted.
func (h *hands) sendPointer(ctx context.Context, look lastLook, a domain.Action, validate func() error) error {
	if err := h.bindPointer(); err != nil {
		return err
	}
	if err := h.sync(); err != nil {
		return errors.Join(err, h.reset())
	}
	out, ok := findWaylandOutput(h.conn.Outputs(), look.output)
	if !ok || int(out.LogicalWidth) != look.logicalW || int(out.LogicalHeight) != look.logicalH {
		return domain.ErrStaleTarget
	}
	proxy := h.conn.OutputProxy(out.Global)
	if proxy == nil {
		return domain.ErrStaleTarget
	}
	p := h.pointers[look.output]
	if p.device == nil || p.global != out.Global {
		if p.device != nil {
			if err := p.device.Destroy(); err != nil {
				return errors.Join(err, h.reset())
			}
		}
		device, err := h.manager.CreateVirtualPointerWithOutput(h.seat, proxy)
		if err != nil {
			return errors.Join(err, h.reset())
		}
		p = screenPointer{global: out.Global, device: device}
		h.pointers[look.output] = p
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	stamp := func() uint32 { return uint32(time.Since(handsClock).Milliseconds()) }
	if err := validate(); err != nil {
		return err
	}
	if err := sendPointer(p.device, stamp, look, a); err != nil {
		return errors.Join(err, h.reset())
	}
	if err := h.sync(); err != nil {
		return errors.Join(err, h.reset())
	}
	return nil
}

// run performs op on the open connection. Ending ctx disconnects it so a
// blocked write or roundtrip returns; a dead connection is dropped so the
// next action reconnects. Disconnecting also destroys the virtual devices,
// which makes the compositor release any key or button they held.
func (h *hands) run(ctx context.Context, op func() error) error {
	conn := h.conn
	dead, err := interruptible(ctx, conn.Display().Close, op)
	if h.conn == conn && (dead || conn.Display().Closed()) {
		err = errors.Join(err, h.reset())
	}
	return err
}

// interruptible runs op, which writes to one Wayland connection. If ctx ends
// first, disconnect is called so op cannot stay blocked, and the connection
// is reported dead once that call has finished. disconnect must be safe to
// call concurrently with op.
func interruptible(ctx context.Context, disconnect func() error, op func() error) (dead bool, err error) {
	cut := make(chan struct{})
	var cutErr error
	stop := context.AfterFunc(ctx, func() {
		cutErr = disconnect()
		close(cut)
	})
	err = op()
	if stop() {
		return false, err
	}
	<-cut
	return true, errors.Join(ctx.Err(), err, cutErr)
}

func (h *hands) open(ctx context.Context) error {
	if h.conn != nil {
		return nil
	}
	if h.display == "" {
		return errors.New("an explicit Wayland display is required")
	}
	conn, err := wayland.Connect(ctx, h.display)
	if err != nil {
		return err
	}
	h.conn = conn
	h.seat, _, err = conn.Bind(wlproto.SeatInterface, 1, wlproto.NewSeat)
	if err != nil {
		return errors.Join(fmt.Errorf("bind wl_seat: %w", err), h.reset())
	}
	return nil
}

func (h *hands) bindPointer() error {
	if h.manager != nil {
		return nil
	}
	var err error
	var version uint32
	h.manager, version, err = h.conn.Bind(wlrvirtualpointer.VirtualPointerManagerInterface, 2, wlrvirtualpointer.NewVirtualPointerManager)
	if err != nil {
		return errors.Join(fmt.Errorf("bind virtual pointer: %w", err), h.reset())
	}
	if version < 2 {
		return errors.Join(errors.New("compositor's virtual pointer cannot target a screen"), h.reset())
	}
	h.pointers = make(map[string]screenPointer)
	return nil
}

func (h *hands) sync() error {
	if err := h.conn.Roundtrip(); err != nil {
		return err
	}
	return h.conn.Dispatch(nil)
}

func (h *hands) close() error {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.closed = true
	return h.reset()
}

func (h *hands) reset() error {
	if h.conn == nil {
		return nil
	}
	// Disconnecting releases all virtual devices and their input state.
	err := h.conn.Close()
	h.conn, h.seat, h.manager, h.pointers = nil, nil, nil, nil
	h.keyboard, h.keys = nil, keyboardState{}
	return err
}

func sendPointer(p pointerDevice, stamp func() uint32, look lastLook, a domain.Action) error {
	if err := p.MotionAbsolute(stamp(), uint32(a.X), uint32(a.Y), uint32(look.imageW), uint32(look.imageH)); err != nil {
		return err
	}
	if err := p.Frame(); err != nil {
		return err
	}
	if a.Tool == domain.ToolScroll {
		if err := p.AxisSource(0); err != nil {
			return err
		}
		if err := p.AxisDiscrete(stamp(), 0, wl.NewFixed(float64(15*a.DY)), int32(a.DY)); err != nil {
			return err
		}
		return p.Frame()
	}
	button := uint32(0x110)
	switch a.Button {
	case "right":
		button = 0x111
	case "middle":
		button = 0x112
	}
	for range a.Count {
		err := p.Button(stamp(), button, 1)
		if err == nil {
			err = p.Frame()
		}
		// The press may already have reached the compositor on a failed write.
		err = errors.Join(err, p.Button(stamp(), button, 0), p.Frame())
		if err != nil {
			return err
		}
	}
	return nil
}

func (h *hands) keyAction(ctx context.Context, a domain.Action, validate func() error) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.closed {
		return context.Canceled
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := h.open(ctx); err != nil {
		return err
	}
	return h.run(ctx, func() error { return h.sendKeys(ctx, a, validate) })
}

// sendKeys runs under run. A cancel during typing disconnects: the release
// of a held key then fails, but the compositor releases the keys of the
// destroyed keyboard.
func (h *hands) sendKeys(ctx context.Context, a domain.Action, validate func() error) error {
	if h.keyboard == nil {
		manager, _, err := h.conn.Bind(virtualkeyboard.VirtualKeyboardManagerInterface, 1, virtualkeyboard.NewVirtualKeyboardManager)
		if err != nil {
			return errors.Join(fmt.Errorf("bind virtual keyboard: %w", err), h.reset())
		}
		h.keyboard, err = manager.CreateVirtualKeyboard(h.seat)
		if err != nil {
			return errors.Join(err, h.reset())
		}
	}
	k := handKeyboard{conn: h.conn, VirtualKeyboard: h.keyboard, validate: validate}
	stamp := func() uint32 { return uint32(time.Since(handsClock).Milliseconds()) }
	var err error
	if a.Tool == domain.ToolPressKey {
		err = h.keys.press(ctx, k, stamp, a.Keys)
	} else {
		err = h.keys.typeText(ctx, k, stamp, a.Text)
	}
	if err == nil {
		err = h.sync()
	}
	if err != nil {
		return errors.Join(err, h.reset())
	}
	return nil
}
