package focus

import (
	"errors"
	"sync"
)

// cleanupQueue transfers destructor requests from protocol callbacks to the
// connection owner without blocking the reader (including during roundtrips).
type cleanupQueue struct {
	mu      sync.Mutex
	pending []func() error
	wake    chan struct{}
}

func newCleanupQueue() *cleanupQueue {
	return &cleanupQueue{wake: make(chan struct{}, 1)}
}

func (q *cleanupQueue) add(destroy func() error) {
	q.mu.Lock()
	q.pending = append(q.pending, destroy)
	q.mu.Unlock()
	select {
	case q.wake <- struct{}{}:
	default:
	}
}

func (q *cleanupQueue) drain() error {
	q.mu.Lock()
	pending := q.pending
	q.pending = nil
	q.mu.Unlock()
	var err error
	for _, destroy := range pending {
		err = errors.Join(err, destroy())
	}
	return err
}
