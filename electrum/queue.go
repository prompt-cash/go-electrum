package electrum

import "sync"

// queue passes notifications to a subscriber without ever blocking the sender or dropping one.
// It is unbounded, so a slow subscriber costs memory instead of missing notifications.
type queue[T any] struct {
	out chan T

	mu    sync.Mutex
	items []T
	wake  chan struct{}
}

// newQueue starts a queue that delivers to q.out in order. When quit closes, q.out is closed and
// anything the subscriber has not read yet is discarded.
func newQueue[T any](quit <-chan struct{}) *queue[T] {
	q := &queue[T]{
		out:  make(chan T, 1),
		wake: make(chan struct{}, 1),
	}
	go q.deliver(quit)
	return q
}

func (q *queue[T]) push(item T) {
	q.mu.Lock()
	q.items = append(q.items, item)
	q.mu.Unlock()

	select {
	case q.wake <- struct{}{}:
	default: // a wake-up is already pending
	}
}

func (q *queue[T]) deliver(quit <-chan struct{}) {
	defer close(q.out)
	for {
		select {
		case <-q.wake:
		case <-quit:
			return
		}

		q.mu.Lock()
		items := q.items
		q.items = nil
		q.mu.Unlock()

		for _, item := range items {
			select {
			case q.out <- item:
			case <-quit:
				return
			}
		}
	}
}
