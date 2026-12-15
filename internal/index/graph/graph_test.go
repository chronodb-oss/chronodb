package graph

import (
	"testing"

	"github.com/chronodb-oss/chronodb/internal/core"
	"github.com/chronodb-oss/chronodb/internal/storage/badger"
)

func TestNeighborsAndIterator(t *testing.T) {
	s := testStore(t)
	g := NewEngine(s)

	e := &core.Edge{ID: 1, Source: 1, Target: 2, Relation: 3, ValidTo: core.CurrentValidTo}
	if err := s.PutEdge(e); err != nil {
		t.Fatal(err)
	}

	n, err := g.Neighbors(1, 0)
	if err != nil {
		t.Fatal(err)
	}
	if len(n) != 1 || n[0] != 2 {
		t.Fatalf("Neighbors: %+v", n)
	}

	it := g.ForwardIter(1, NoTemporalFilter, 0)
	var count int
	for it.Next() {
		count++
	}
	if err := it.Close(); err != nil {
		t.Fatalf("close it: %v", err)
	}
	if count != 1 {
		t.Fatalf("iterator count: %d", count)
	}
}

func TestNeighborsAtFiltersTime(t *testing.T) {
	s := testStore(t)
	g := NewEngine(s)
	validAt := int64(5000)

	// Valid 1000–9000 at validAt=5000
	e := &core.Edge{
		ID: 1, Source: 10, Target: 20, Relation: 1,
		ValidFrom: 1000, ValidTo: 9000,
	}
	if err := s.PutEdge(e); err != nil {
		t.Fatal(err)
	}

	n, err := g.NeighborsAt(10, 0, validAt)
	if err != nil {
		t.Fatal(err)
	}
	if len(n) != 1 {
		t.Fatalf("expected 1 neighbor, got %v", n)
	}

	n2, err := g.NeighborsAt(10, 0, 10000)
	if err != nil {
		t.Fatal(err)
	}
	if len(n2) != 0 {
		t.Fatalf("expected 0 neighbors after expiry, got %v", n2)
	}
}

func TestBFSRespectsDepth(t *testing.T) {
	s := testStore(t)
	g := NewEngine(s)
	// 1 -> 2 -> 3
	for _, e := range []*core.Edge{
		{ID: 1, Source: 1, Target: 2, Relation: 1, ValidTo: core.CurrentValidTo},
		{ID: 2, Source: 2, Target: 3, Relation: 1, ValidTo: core.CurrentValidTo},
	} {
		if err := s.PutEdge(e); err != nil {
			t.Fatal(err)
		}
	}
	edges, err := g.BFS(1, 1, core.NowValidTime())
	if err != nil {
		t.Fatal(err)
	}
	if len(edges) != 1 {
		t.Fatalf("depth1: want 1 edge, got %d", len(edges))
	}
	edges2, err := g.BFS(1, 2, core.NowValidTime())
	if err != nil {
		t.Fatal(err)
	}
	if len(edges2) != 2 {
		t.Fatalf("depth2: want 2 edges, got %d", len(edges2))
	}
}

func TestBFSCutsWhenMiddleEdgeInvalid(t *testing.T) {
	s := testStore(t)
	g := NewEngine(s)
	validAt := int64(5000)

	if err := s.PutEdge(&core.Edge{ID: 1, Source: 1, Target: 2, Relation: 1, ValidFrom: 0, ValidTo: core.CurrentValidTo}); err != nil {
		t.Fatal(err)
	}
	// 2->3 only valid after 10000
	if err := s.PutEdge(&core.Edge{ID: 2, Source: 2, Target: 3, Relation: 1, ValidFrom: 10000, ValidTo: core.CurrentValidTo}); err != nil {
		t.Fatal(err)
	}

	edges, err := g.BFS(1, 3, validAt)
	if err != nil {
		t.Fatal(err)
	}
	if len(edges) != 1 {
		t.Fatalf("expected only first hop, got %d edges", len(edges))
	}
}

func testStore(t *testing.T) *badger.Store {
	t.Helper()
	dir := t.TempDir()
	st, err := badger.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := st.Close(); err != nil {
			t.Errorf("close st: %v", err)
		}
	})
	return st
}

func TestForwardIterValidToExclusive(t *testing.T) {
	s := testStore(t)
	g := NewEngine(s)
	if err := s.PutEdge(&core.Edge{ID: 1, Source: 1, Target: 2, Relation: 1, ValidFrom: 100, ValidTo: 200}); err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		at   int64
		want int
	}{{100, 1}, {199, 1}, {200, 0}} {
		got, err := g.NeighborsAt(1, 0, c.at)
		if err != nil {
			t.Fatal(err)
		}
		if len(got) != c.want {
			t.Errorf("validAt=%d: %d neighbors, want %d", c.at, len(got), c.want)
		}
	}
}
