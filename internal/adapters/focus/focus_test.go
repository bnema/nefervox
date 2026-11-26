package focus

import (
	"context"
	"encoding/binary"
	"errors"
	"sync"
	"testing"
	"testing/synctest"
)

func states(values ...uint32) []byte {
	b := make([]byte, 4*len(values))
	for i, v := range values {
		binary.LittleEndian.PutUint32(b[i*4:], v)
	}
	return b
}

func expectChanged(t *testing.T, tr *tracker, want bool) {
	t.Helper()
	select {
	case <-tr.changed:
		if !want {
			t.Fatal("unexpected focus change")
		}
	default:
		if want {
			t.Fatal("missing focus change")
		}
	}
}

func TestBaselineAndChange(t *testing.T) {
	tr := newTracker()
	tr.state(1, states(2))
	tr.done(1)
	expectChanged(t, tr, false)
	tr.start()
	tr.state(2, states(2))
	expectChanged(t, tr, false) // state is not committed before done
	tr.done(2)
	expectChanged(t, tr, true)
	tr.done(2)
	tr.closed(1)
	tr.closed(2) // only closes once
	expectChanged(t, tr, true)
}

func TestBaselineClosed(t *testing.T) {
	tr := newTracker()
	tr.state(1, states(2))
	tr.done(1)
	tr.start()
	tr.closed(2)
	expectChanged(t, tr, false)
	tr.closed(1)
	expectChanged(t, tr, true)
}

func TestNoWindowAtStart(t *testing.T) {
	tr := newTracker()
	tr.start()
	tr.state(1, states(0))
	tr.done(1)
	expectChanged(t, tr, false)
	tr.state(1, states(2))
	tr.done(1)
	expectChanged(t, tr, true)
}

func TestRepeatedDoneWithoutChange(t *testing.T) {
	tr := newTracker()
	tr.state(1, states(2))
	tr.done(1)
	tr.start()
	for range 3 {
		tr.done(1)
		tr.state(1, states(0, 2, 3))
		tr.done(1)
		tr.state(2, states(0))
		tr.done(2)
	}
	expectChanged(t, tr, false)
	tr.state(1, nil)
	tr.done(1)
	expectChanged(t, tr, true) // losing focus to no window also stops typing
}

func TestStateParsing(t *testing.T) {
	for _, tc := range []struct {
		name string
		data []byte
		want bool
	}{
		{"empty", nil, false},
		{"activated", states(2), true},
		{"other states", states(0, 1, 3), false},
		{"among others", states(0, 2, 3), true},
		{"big endian is not activated", []byte{0, 0, 0, 2}, false},
		{"partial trailing value", []byte{0, 0, 0, 0, 2}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := activated(tc.data); got != tc.want {
				t.Fatalf("activated = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestTrackerConcurrentCallbacks(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		tr := newTracker()
		tr.start()
		var wg sync.WaitGroup
		for i := uint64(1); i <= 8; i++ {
			wg.Add(1)
			go func(id uint64) {
				defer wg.Done()
				for range 100 {
					tr.state(id, states(2))
					tr.done(id)
					tr.closed(id)
				}
			}(i)
		}
		wg.Wait()
		expectChanged(t, tr, true)
	})
}

// A canceled context is rejected before dialing, even with a real compositor
// present in the environment.
func TestWatchCanceledBeforeConnect(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	w, err := (Watcher{}).Watch(ctx)
	if w != nil || !errors.Is(err, context.Canceled) {
		t.Fatalf("Watch = %v, %v; want nil, context.Canceled", w, err)
	}
}

func TestCloseConcurrentAndIdempotent(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		w := &watch{tracker: newTracker(), stop: make(chan struct{}), done: make(chan struct{})}
		sentinel := errors.New("cleanup error")
		go func() {
			<-w.stop
			w.err = sentinel
			close(w.done)
		}()
		var wg sync.WaitGroup
		for range 8 {
			wg.Add(1)
			go func() {
				defer wg.Done()
				if err := w.Close(); !errors.Is(err, sentinel) {
					t.Errorf("Close = %v", err)
				}
			}()
		}
		wg.Wait()
	})
}
