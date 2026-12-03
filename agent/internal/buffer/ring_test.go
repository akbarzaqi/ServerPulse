package buffer

import (
	"sync"
	"testing"
	"time"
)

func TestRingBufferBoundedCapacity(t *testing.T) {
	t.Parallel()

	rb := New[int](DefaultCapacity) // 360
	if rb.Cap() != 360 {
		t.Fatalf("expected default capacity 360, got %d", rb.Cap())
	}

	// Push 400 items into a capacity-360 ring buffer.
	for i := 0; i < 400; i++ {
		rb.Push(i)
	}

	if rb.Len() != 360 {
		t.Fatalf("expected len 360 after pushing 400 items, got %d", rb.Len())
	}

	// Drain must return items 40..399 in FIFO order (oldest 40 dropped).
	drained := rb.Drain()
	if len(drained) != 360 {
		t.Fatalf("expected 360 drained items, got %d", len(drained))
	}
	for i, got := range drained {
		want := 40 + i
		if got != want {
			t.Fatalf("drained[%d] = %d, want %d", i, got, want)
		}
	}

	if rb.Len() != 0 {
		t.Fatalf("expected empty buffer after drain, got len %d", rb.Len())
	}
	if again := rb.Drain(); len(again) != 0 {
		t.Fatalf("expected empty slice on second drain, got %d items", len(again))
	}
}

func TestRingBufferPushFrontAndConcurrency(t *testing.T) {
	t.Parallel()

	rb := New[time.Time](4)
	base := time.Date(2026, 12, 3, 10, 0, 0, 0, time.UTC)

	rb.Push(base.Add(1 * time.Second))
	rb.Push(base.Add(2 * time.Second))
	// Re-queue older batch at front, respecting capacity.
	rb.Prepend([]time.Time{base.Add(-2 * time.Second), base.Add(-1 * time.Second), base})

	got := rb.Drain()
	// Capacity is 4, so newest 4 items survive in chronological order: -1s, 0s, +1s, +2s.
	want := []time.Time{
		base.Add(-1 * time.Second),
		base,
		base.Add(1 * time.Second),
		base.Add(2 * time.Second),
	}
	if len(got) != len(want) {
		t.Fatalf("got %d items, want %d", len(got), len(want))
	}
	for i := range want {
		if !got[i].Equal(want[i]) {
			t.Fatalf("got[%d]=%v, want %v", i, got[i], want[i])
		}
	}

	// Concurrent push/len/drain smoke check under -race.
	var wg sync.WaitGroup
	for g := 0; g < 8; g++ {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			for i := 0; i < 100; i++ {
				rb.Push(base.Add(time.Duration(id*100+i) * time.Millisecond))
				_ = rb.Len()
			}
		}(g)
	}
	wg.Wait()
	if rb.Len() != 4 {
		t.Fatalf("expected full buffer len 4, got %d", rb.Len())
	}
}
