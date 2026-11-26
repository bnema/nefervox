package vkbd

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/stretchr/testify/mock"

	vkbdmocks "bnema.dev/nefervox/internal/mocks/vkbd"
)

var errOutput = errors.New("injected output failure")

// emitterRecord is the state behind a MockEmitter: what the session sent,
// decoded through the uploaded keymaps, plus injected failures.
type emitterRecord struct {
	maps                          []string
	symbols                       map[uint32]uint32
	output                        []uint32
	states                        []uint32
	codes                         []uint32
	modifiersCount, trips, closes int

	calls    int // Key calls, including failed ones
	failAt   int // Key call that fails
	cancelAt int // Key call after which cancel runs
	cancel   context.CancelFunc
	tripAt   []int // len(output) at each roundtrip
	failTrip bool

	// stalled models a stalled compositor: the roundtrip blocks until the
	// transport is closed. stallUpload also stalls keymap uploads.
	stalled      bool
	stallUpload  bool
	entered      chan struct{}
	disconnected chan struct{}
}

func (r *emitterRecord) key(_ uint32, code, state uint32) error {
	r.calls++
	if r.calls == r.failAt {
		return errOutput
	}
	r.codes = append(r.codes, code)
	r.states = append(r.states, state)
	if state == keyPressed {
		r.output = append(r.output, r.symbols[code])
	}
	if r.calls == r.cancelAt {
		r.cancel()
	}
	return nil
}

func (r *emitterRecord) keymap(ctx context.Context, km string) error {
	if r.stallUpload {
		return r.finish(ctx)
	}
	r.maps = append(r.maps, km)
	r.symbols = map[uint32]uint32{}
	for _, line := range strings.Split(km, "\n") {
		var code, sym uint32
		if n, _ := fmt.Sscanf(line, "key <K%d> {[ 0x%x ]};", &code, &sym); n == 2 {
			r.symbols[code] = sym
		}
	}
	return nil
}

func (r *emitterRecord) finish(ctx context.Context) error {
	if r.stalled {
		return canceledRoundtrip(ctx, func() error {
			close(r.entered)
			<-r.disconnected
			return errOutput
		}, func() error { close(r.disconnected); return errOutput })
	}
	return canceledRoundtrip(ctx, r.roundtrip, func() error { return nil })
}

func (r *emitterRecord) roundtrip() error {
	r.tripAt = append(r.tripAt, len(r.output))
	if r.failTrip {
		return errOutput
	}
	r.trips++
	return nil
}

func (r *emitterRecord) stall(upload bool) {
	r.stalled, r.stallUpload = true, upload
	r.entered, r.disconnected = make(chan struct{}), make(chan struct{})
}

// newEmitter returns a MockEmitter backed by r.
func newEmitter(t *testing.T, r *emitterRecord) *vkbdmocks.MockEmitter {
	m := vkbdmocks.NewMockEmitter(t)
	m.EXPECT().Key(mock.Anything, mock.Anything, mock.Anything).RunAndReturn(r.key).Maybe()
	m.EXPECT().Keymap(mock.Anything, mock.Anything).RunAndReturn(r.keymap).Maybe()
	m.EXPECT().Modifiers().RunAndReturn(func() error { r.modifiersCount++; return nil }).Maybe()
	m.EXPECT().Finish(mock.Anything).RunAndReturn(r.finish).Maybe()
	m.EXPECT().Close().RunAndReturn(func() error { r.closes++; return nil }).Maybe()
	return m
}
