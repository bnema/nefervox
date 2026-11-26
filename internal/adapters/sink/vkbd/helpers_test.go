package vkbd

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"

	vkbdmocks "bnema.dev/nefervox/internal/mocks/vkbd"
)

var errOutput = errors.New("injected output failure")

// captureKeymaps appends every uploaded keymap to maps.
func captureKeymaps(em *vkbdmocks.MockEmitter, maps *[]string) {
	em.EXPECT().Keymap(mock.Anything, mock.Anything).Run(func(_ context.Context, km string) {
		*maps = append(*maps, km)
	}).Return(nil)
}

// captureKey returns a Key run func recording the code, the state and how
// many keymaps were uploaded when the key was sent.
func captureKey(maps *[]string, codes, states *[]uint32, active *[]int) func(uint32, uint32, uint32) {
	return func(_, code, state uint32) {
		*codes, *states, *active = append(*codes, code), append(*states, state), append(*active, len(*maps))
	}
}

// captureKeys is the catch-all Key expectation.
func captureKeys(em *vkbdmocks.MockEmitter, run func(uint32, uint32, uint32)) {
	em.EXPECT().Key(mock.Anything, mock.Anything, mock.Anything).Run(run).Return(nil)
}

// captureFinish is the catch-all Finish expectation; it records the number of
// presses sent before each roundtrip (every press is released by then).
func captureFinish(em *vkbdmocks.MockEmitter, trips *[]int, codes *[]uint32, err error) {
	em.EXPECT().Finish(mock.Anything).Run(func(context.Context) {
		*trips = append(*trips, len(*codes)/2)
	}).Return(err)
}

// assertKeymapFirst checks that no modifiers reached the compositor before a
// keymap: it rejects them with a "no keymap" protocol error. Call it after the
// action.
func assertKeymapFirst(t *testing.T, em *vkbdmocks.MockEmitter) {
	t.Helper()
	for _, c := range em.Calls {
		switch c.Method {
		case "Keymap":
			return
		case "Modifiers", "Key":
			t.Errorf("%s sent before any keymap", c.Method)
			return
		}
	}
}

// stall models a compositor whose roundtrip blocks until the transport is closed.
func stall(entered, disconnected chan struct{}) func(context.Context) error {
	return func(ctx context.Context) error {
		return canceledRoundtrip(ctx, func() error {
			close(entered)
			<-disconnected
			return errOutput
		}, func() error { close(disconnected); return errOutput })
	}
}

func keyCalls(em *vkbdmocks.MockEmitter) int {
	n := 0
	for _, c := range em.Calls {
		if c.Method == "Key" {
			n++
		}
	}
	return n
}

func keymapSymbols(km string) map[uint32]uint32 {
	symbols := map[uint32]uint32{}
	for _, line := range strings.Split(km, "\n") {
		var code, sym uint32
		if n, _ := fmt.Sscanf(line, "key <K%d> {[ 0x%x ]};", &code, &sym); n == 2 {
			symbols[code] = sym
		}
	}
	return symbols
}

// pressedSymbols decodes pressed codes through the keymap active at each press.
func pressedSymbols(t *testing.T, maps []string, codes, states []uint32, active []int) []uint32 {
	t.Helper()
	var out []uint32
	for i, code := range codes {
		if states[i] != keyPressed {
			continue
		}
		require.Positive(t, active[i], "key sent before any keymap")
		out = append(out, keymapSymbols(maps[active[i]-1])[code])
	}
	return out
}
