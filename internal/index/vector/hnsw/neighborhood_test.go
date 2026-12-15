package hnsw

import (
	"testing"
)

func TestFloatNeighborhoodEmptyGraph(t *testing.T) {
	g := NewFloatGraph()
	_, _, err := FloatNeighborhood(g, 1, 1)
	if err != ErrNeighborNotIndexed {
		t.Fatalf("want ErrNeighborNotIndexed, got %v", err)
	}
}

func TestSQ8NeighborhoodEmptyGraph(t *testing.T) {
	g := NewGraph()
	_, _, err := SQ8Neighborhood(g, 1, 1)
	if err != ErrNeighborNotIndexed {
		t.Fatalf("want ErrNeighborNotIndexed, got %v", err)
	}
}
