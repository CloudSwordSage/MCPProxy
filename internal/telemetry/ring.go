package telemetry

import "sync"

// RingBuffer is a fixed-capacity FIFO buffer that overwrites the oldest entry.
type RingBuffer[T any] struct {
	mu       sync.Mutex
	capacity int
	items    []T
}

// NewRingBuffer creates a ring buffer holding at most capacity entries.
func NewRingBuffer[T any](capacity int) *RingBuffer[T] {
	if capacity < 1 {
		capacity = 1
	}
	return &RingBuffer[T]{capacity: capacity, items: make([]T, 0, capacity)}
}

// Append adds v, dropping the oldest entry when full.
func (r *RingBuffer[T]) Append(v T) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if len(r.items) < r.capacity {
		r.items = append(r.items, v)
		return
	}
	copy(r.items, r.items[1:])
	r.items[len(r.items)-1] = v
}

// Snapshot returns a chronological copy of the buffered entries.
func (r *RingBuffer[T]) Snapshot() []T {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := make([]T, len(r.items))
	copy(out, r.items)
	return out
}

// Clear removes all entries.
func (r *RingBuffer[T]) Clear() {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.items = r.items[:0]
}

// Len returns the current number of entries.
func (r *RingBuffer[T]) Len() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return len(r.items)
}

// pendingQueue is a bounded non-blocking FIFO queue that drops the oldest
// entry when full and counts drops.
type pendingQueue[T any] struct {
	mu       sync.Mutex
	capacity int
	items    []T
	dropped  uint64
}

func newPendingQueue[T any](capacity int) *pendingQueue[T] {
	if capacity < 1 {
		capacity = 1
	}
	return &pendingQueue[T]{capacity: capacity}
}

func (q *pendingQueue[T]) push(item T) {
	q.mu.Lock()
	defer q.mu.Unlock()
	if len(q.items) >= q.capacity {
		copy(q.items, q.items[1:])
		q.items[len(q.items)-1] = item
		q.dropped++
		return
	}
	q.items = append(q.items, item)
}

func (q *pendingQueue[T]) drain() []T {
	q.mu.Lock()
	defer q.mu.Unlock()
	if len(q.items) == 0 {
		return nil
	}
	out := make([]T, len(q.items))
	copy(out, q.items)
	q.items = q.items[:0]
	return out
}

// retain keeps only entries for which keep returns true.
func (q *pendingQueue[T]) retain(keep func(T) bool) {
	q.mu.Lock()
	defer q.mu.Unlock()
	kept := q.items[:0]
	for _, item := range q.items {
		if keep(item) {
			kept = append(kept, item)
		}
	}
	q.items = kept
}

func (q *pendingQueue[T]) Dropped() uint64 {
	q.mu.Lock()
	defer q.mu.Unlock()
	return q.dropped
}
