package focus

import (
	"encoding/binary"
	"sync"
)

// tracker has no protocol dependencies. Zero is the identity of no window.
// State is pending until done; IDs are assigned locally and never reused.
type tracker struct {
	mu               sync.Mutex
	pending          map[uint64]bool
	active, baseline uint64
	started          bool
	changed          chan struct{}
	signaled         bool
}

func newTracker() *tracker {
	return &tracker{pending: make(map[uint64]bool), changed: make(chan struct{})}
}

func activated(state []byte) bool {
	for len(state) >= 4 {
		if binary.LittleEndian.Uint32(state[:4]) == 2 {
			return true
		}
		state = state[4:]
	}
	return false
}

func (t *tracker) state(id uint64, state []byte) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.pending[id] = activated(state)
}

func (t *tracker) done(id uint64) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if active, ok := t.pending[id]; ok {
		if active {
			t.active = id
		} else if t.active == id {
			t.active = 0
		}
		delete(t.pending, id)
	}
	t.check()
}

func (t *tracker) closed(id uint64) {
	t.mu.Lock()
	defer t.mu.Unlock()
	delete(t.pending, id)
	if t.active == id {
		t.active = 0
	}
	if t.started && t.baseline == id {
		t.signal()
	}
	t.check()
}

func (t *tracker) start() {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.baseline, t.started = t.active, true
}

func (t *tracker) check() {
	if t.started && t.active != t.baseline {
		t.signal()
	}
}

func (t *tracker) signal() {
	if !t.signaled {
		close(t.changed)
		t.signaled = true
	}
}
