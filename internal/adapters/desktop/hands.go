package desktop

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"time"

	"bnema.dev/go-wayland-bindings/client/virtualkeyboard"
	"bnema.dev/go-wayland-bindings/client/wayland"
	"bnema.dev/go-wayland-bindings/client/wlrvirtualpointer"
	"bnema.dev/neferclient"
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
	conn     *neferclient.Conn
	seat     *wayland.Seat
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
	if err := h.openPointer(ctx); err != nil {
		return err
	}
	if err := h.sync(ctx); err != nil {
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
	if err := h.sync(ctx); err != nil {
		return errors.Join(err, h.reset())
	}
	return nil
}

func (h *hands) open(ctx context.Context) error {
	if h.conn != nil {
		return nil
	}
	if h.display == "" {
		return errors.New("an explicit Wayland display is required")
	}
	conn, err := neferclient.Connect(ctx, h.display)
	if err != nil {
		return err
	}
	h.conn = conn
	h.seat, _, err = conn.Bind(wayland.SeatInterface, 1, wayland.NewSeat)
	if err != nil {
		return errors.Join(fmt.Errorf("bind wl_seat: %w", err), h.reset())
	}
	return nil
}

func (h *hands) openPointer(ctx context.Context) error {
	if err := h.open(ctx); err != nil {
		return err
	}
	if h.manager != nil {
		return nil
	}
	var err error
	conn := h.conn
	var version uint32
	h.manager, version, err = conn.Bind(wlrvirtualpointer.VirtualPointerManagerInterface, 2, wlrvirtualpointer.NewVirtualPointerManager)
	if err != nil {
		return errors.Join(fmt.Errorf("bind virtual pointer: %w", err), h.reset())
	}
	if version < 2 {
		return errors.Join(errors.New("compositor's virtual pointer cannot target a screen"), h.reset())
	}
	h.pointers = make(map[string]screenPointer)
	return nil
}

func (h *hands) sync(ctx context.Context) error {
	return syncHandsConn(ctx, h.conn, func() error { return h.conn.Dispatch(nil) })
}

func syncHandsConn(ctx context.Context, conn *neferclient.Conn, dispatch func() error) error {
	canceled := make(chan struct{})
	stop := context.AfterFunc(ctx, func() { _ = conn.Display().Close(); close(canceled) })
	err := conn.Roundtrip()
	if !stop() {
		<-canceled
		return errors.Join(ctx.Err(), err)
	}
	if err != nil {
		return err
	}
	return dispatch()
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
		err = h.sync(ctx)
	}
	if err != nil {
		return errors.Join(err, h.reset())
	}
	return nil
}
