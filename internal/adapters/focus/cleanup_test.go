package focus

import (
	"errors"
	"sync"
	"testing"
	"testing/synctest"
)

func TestCleanupQueue(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		q := newCleanupQueue()
		sentinel := errors.New("destroy failed")
		calls := 0
		var producers sync.WaitGroup
		producers.Add(1)
		go func() {
			defer producers.Done()
			for i := range 100 {
				q.add(func() error { calls++; return nil })
				if i == 50 {
					q.add(func() error { calls++; return sentinel })
				}
			}
		}()
		producers.Wait() // enqueueing must not wait for the owner
		if calls != 0 {
			t.Fatal("destructor ran on producer")
		}
		select {
		case <-q.wake:
		default:
			t.Fatal("owner not notified")
		}
		if err := q.drain(); !errors.Is(err, sentinel) {
			t.Fatalf("drain: %v", err)
		}
		if calls != 101 {
			t.Fatalf("destructor calls = %d, want 101", calls)
		}
		if err := q.drain(); err != nil {
			t.Fatal(err)
		}
		if calls != 101 {
			t.Fatal("destructors ran twice")
		}
	})
}
