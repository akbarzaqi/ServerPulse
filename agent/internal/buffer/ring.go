// Package buffer provides a bounded in-memory FIFO that drops the oldest items when full.
package buffer

import "sync"

// DefaultCapacity holds one hour of samples at a 10s interval.
const DefaultCapacity = 360

// Ring is a goroutine-safe bounded FIFO buffer.
type Ring[T any] struct {
	mu    sync.Mutex
	cap   int
	items []T
}

// New returns a Ring with the given capacity (DefaultCapacity if <= 0).
func New[T any](capacity int) *Ring[T] {
	if capacity <= 0 {
		capacity = DefaultCapacity
	}
	return &Ring[T]{cap: capacity}
}

// Cap returns the maximum number of items retained.
func (r *Ring[T]) Cap() int { return r.cap }

// Len returns the number of buffered items.
func (r *Ring[T]) Len() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return len(r.items)
}

// Push appends an item, dropping the oldest when over capacity.
func (r *Ring[T]) Push(v T) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.items = append(r.items, v)
	r.trim()
}

// Prepend re-queues older items at the front; the newest items survive if over capacity.
func (r *Ring[T]) Prepend(older []T) {
	r.mu.Lock()
	defer r.mu.Unlock()
	merged := make([]T, 0, len(older)+len(r.items))
	merged = append(merged, older...)
	merged = append(merged, r.items...)
	r.items = merged
	r.trim()
}

// Drain removes and returns all items oldest-first.
func (r *Ring[T]) Drain() []T {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := r.items
	r.items = nil
	if out == nil {
		return []T{}
	}
	return out
}

func (r *Ring[T]) trim() {
	if over := len(r.items) - r.cap; over > 0 {
		trimmed := make([]T, r.cap)
		copy(trimmed, r.items[over:])
		r.items = trimmed
	}
}
