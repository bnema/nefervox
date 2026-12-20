package desktop

import (
	"errors"
	"testing"

	"bnema.dev/wlturbo/wl"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"

	"bnema.dev/nefervox/internal/domain"
)

func TestSendPointer(t *testing.T) {
	failure := errors.New("button write failed")
	for _, tt := range []struct {
		name   string
		button string
		count  int
		code   uint32
		dy     int
		fail   error
	}{
		{name: "single", button: "left", count: 1, code: 0x110},
		{name: "double", button: "left", count: 2, code: 0x110},
		{name: "right", button: "right", count: 1, code: 0x111},
		{name: "middle", button: "middle", count: 1, code: 0x112},
		{name: "scroll down", dy: 3},
		{name: "scroll up", dy: -2},
		{name: "release after failed press", button: "left", count: 1, code: 0x110, fail: failure},
	} {
		t.Run(tt.name, func(t *testing.T) {
			p := newPointerDeviceDouble(t)
			frame := func() *mock.Call { return p.EXPECT().Frame().Return(nil).Once() }
			calls := []*mock.Call{p.EXPECT().MotionAbsolute(uint32(1), uint32(20), uint32(30), uint32(800), uint32(600)).Return(nil).Once(), frame()}
			a := domain.Action{Tool: domain.ToolClick, X: 20, Y: 30, Button: tt.button, Count: tt.count, DY: tt.dy}
			if tt.dy != 0 {
				a.Tool = domain.ToolScroll
				calls = append(calls, p.EXPECT().AxisSource(uint32(0)).Return(nil).Once(), p.EXPECT().AxisDiscrete(uint32(2), uint32(0), wl.NewFixed(float64(15*tt.dy)), int32(tt.dy)).Return(nil).Once(), frame())
			} else {
				for i := range tt.count {
					calls = append(calls, p.EXPECT().Button(uint32(2+2*i), tt.code, uint32(1)).Return(tt.fail).Once())
					if tt.fail == nil {
						calls = append(calls, frame())
					}
					calls = append(calls, p.EXPECT().Button(uint32(3+2*i), tt.code, uint32(0)).Return(nil).Once(), frame())
				}
			}
			mock.InOrder(calls...)
			var now uint32
			err := sendPointer(p, func() uint32 { now++; return now }, lastLook{imageW: 800, imageH: 600}, a)
			require.ErrorIs(t, err, tt.fail)
		})
	}
}
