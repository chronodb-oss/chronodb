package hnsw

import (
	"errors"
	"slices"
	"testing"
)

func TestNeighborhood(t *testing.T) {
	g := New[float32](MetricL2)
	if _, _, err := g.Neighborhood(1, 1); !errors.Is(err, ErrNeighborNotIndexed) {
		t.Fatalf("empty index: err = %v", err)
	}
	for i := range uint64(5) {
		g.Add(MakeFloatNode(i+1, []float32{float32(i), 0}))
	}
	g.Add(MakeFloatNode(6, []float32{0, 0})) // a copy of 1, sharing its node
	ids, links, err := g.Neighborhood(6, 0)
	if err != nil || !slices.Equal(ids, []uint64{6}) || len(links) != 0 {
		t.Fatalf("0 hops: %v, %v, %v", ids, links, err)
	}
	ids, links, err = g.Neighborhood(6, 10)
	if err != nil || !slices.Equal(ids, []uint64{1, 2, 3, 4, 5, 6}) {
		t.Fatalf("all hops: %v, %v", ids, err)
	}
	if !slices.Contains(links, NeighborLink{Src: 1, Tgt: 6}) || !slices.Contains(links, NeighborLink{Src: 1, Tgt: 2, Weight: 1}) {
		t.Fatalf("links = %v", links)
	}
	g.Delete(1) // 6 still hangs off its node
	if ids, _, err = g.Neighborhood(6, 10); err != nil || !slices.Equal(ids, []uint64{2, 3, 4, 5, 6}) {
		t.Fatalf("after a delete: %v, %v", ids, err)
	}
}
