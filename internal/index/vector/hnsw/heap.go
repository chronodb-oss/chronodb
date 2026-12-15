// Adapted from github.com/coder/hnsw (CC0). See heap package there.
package hnsw

import "container/heap"

// Lessable defines a total order for heap elements.
type Lessable[T any] interface {
	Less(T) bool
}

type innerHeap[T Lessable[T]] struct {
	data []T
}

func (h *innerHeap[T]) Len() int { return len(h.data) }

func (h *innerHeap[T]) Less(i, j int) bool {
	return h.data[i].Less(h.data[j])
}

func (h *innerHeap[T]) Swap(i, j int) {
	h.data[i], h.data[j] = h.data[j], h.data[i]
}

func (h *innerHeap[T]) Push(x interface{}) {
	h.data = append(h.data, x.(T))
}

func (h *innerHeap[T]) Pop() interface{} {
	n := len(h.data)
	x := h.data[n-1]
	h.data = h.data[:n-1]
	return x
}

// Heap is a min-heap wrapper (minimum at index 0 per Less).
type Heap[T Lessable[T]] struct {
	inner innerHeap[T]
}

// Init establishes heap invariants.
func (h *Heap[T]) Init(d []T) {
	h.inner.data = d
	heap.Init(&h.inner)
}

// Len returns element count.
func (h *Heap[T]) Len() int { return h.inner.Len() }

// Push adds x.
func (h *Heap[T]) Push(x T) {
	heap.Push(&h.inner, x)
}

// Pop removes and returns the minimum.
func (h *Heap[T]) Pop() T {
	return heap.Pop(&h.inner).(T)
}

// PopLast removes and returns the maximum distance element (scans leaves of the min-heap).
func (h *Heap[T]) PopLast() T {
	n := h.Len()
	if n == 0 {
		var zero T
		return zero
	}
	if n == 1 {
		return heap.Pop(&h.inner).(T)
	}
	maxIdx := maxLeafIndex(&h.inner)
	return heap.Remove(&h.inner, maxIdx).(T)
}

// Remove removes i-th element.
func (h *Heap[T]) Remove(i int) T {
	return heap.Remove(&h.inner, i).(T)
}

// Min returns the minimum element.
func (h *Heap[T]) Min() T {
	return h.inner.data[0]
}

// Max returns the maximum element (among min-heap leaves — the farthest in a distance-ordered set).
func (h *Heap[T]) Max() T {
	n := h.Len()
	if n == 0 {
		var zero T
		return zero
	}
	if n == 1 {
		return h.inner.data[0]
	}
	maxIdx := maxLeafIndex(&h.inner)
	return h.inner.data[maxIdx]
}

func maxLeafIndex[T Lessable[T]](h *innerHeap[T]) int {
	n := h.Len()
	// Leaves occupy indices [n/2, n-1] in a binary heap (0-based).
	maxIdx := n / 2
	for i := maxIdx + 1; i < n; i++ {
		if h.data[maxIdx].Less(h.data[i]) {
			maxIdx = i
		}
	}
	return maxIdx
}

// Slice returns underlying data.
func (h *Heap[T]) Slice() []T {
	return h.inner.data
}
