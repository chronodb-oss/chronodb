package index

import (
	"testing"

	"github.com/chronodb-oss/chronodb/internal/core"
	"github.com/chronodb-oss/chronodb/internal/index/attribute"
	"github.com/chronodb-oss/chronodb/internal/index/vector"
	"github.com/chronodb-oss/chronodb/internal/storage/badger"
)

func TestCompositeIndexerAddAndNeighbors(t *testing.T) {
	s := testStore(t)
	r := attribute.NewRegistry(s)
	idx := NewCompositeIndexer(s, r)
	t.Cleanup(func() { idx.Close() })

	e := &core.Edge{ID: 1, Source: 5, Target: 7, Relation: 2, ValidTo: core.CurrentValidTo}
	if err := idx.AddEdge(e); err != nil {
		t.Fatal(err)
	}

	n, err := idx.Neighbors(5, 0)
	if err != nil {
		t.Fatal(err)
	}
	if len(n) != 1 || n[0] != 7 {
		t.Fatalf("neighbors: %v", n)
	}
}

func TestBruteForceQuery(t *testing.T) {
	s := testStore(t)
	reg := attribute.NewRegistry(s)
	bm := attribute.NewBitmapIndex(reg, s)
	t.Cleanup(func() { bm.Close() })

	kid, err := reg.InternKey("tier")
	if err != nil {
		t.Fatal(err)
	}
	tagGold, err := reg.InternTag("tier", "gold")
	if err != nil {
		t.Fatal(err)
	}

	e := &core.Edge{
		ID: 1, Source: 100, Target: 200, Relation: 1,
		ValidTo: core.CurrentValidTo, AttrIDs: []uint32{tagGold},
	}
	if err := s.PutEdge(e); err != nil {
		t.Fatal(err)
	}
	if err := bm.AddEdge(e); err != nil {
		t.Fatal(err)
	}

	out, err := BruteForceQuery(bm, s, map[uint32]string{kid: "gold"}, 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	if len(out) != 1 || out[0].ID != 1 {
		t.Fatalf("brute force: %+v", out)
	}

	out2, err := BruteForceQuery(bm, s, map[uint32]string{kid: "gold"}, 100, 0)
	if err != nil {
		t.Fatal(err)
	}
	if len(out2) != 1 {
		t.Fatalf("with startNode incident: want 1, got %d", len(out2))
	}

	out3, err := BruteForceQuery(bm, s, map[uint32]string{kid: "gold"}, 999, 0)
	if err != nil {
		t.Fatal(err)
	}
	if len(out3) != 0 {
		t.Fatalf("non-incident startNode: want 0, got %d", len(out3))
	}
}

func TestBruteForceEmptyFilter(t *testing.T) {
	s := testStore(t)
	reg := attribute.NewRegistry(s)
	bm := attribute.NewBitmapIndex(reg, s)
	t.Cleanup(func() { bm.Close() })
	_, err := BruteForceQuery(bm, s, nil, 0, 0)
	if err != attribute.ErrEmptyFilter {
		t.Fatalf("expected ErrEmptyFilter, got %v", err)
	}
}

func TestBruteForceOverflow(t *testing.T) {
	s := testStore(t)
	reg := attribute.NewRegistry(s)
	bm := attribute.NewBitmapIndex(reg, s)
	t.Cleanup(func() { bm.Close() })
	_, err := BruteForceQuery(bm, s, map[uint32]string{1: "x"}, 0, 1<<32+1)
	if err != ErrPhase1IDOverflow {
		t.Fatalf("expected ErrPhase1IDOverflow, got %v", err)
	}
}

func TestCompositeVectorSearchFused(t *testing.T) {
	s := testStore(t)
	r := attribute.NewRegistry(s)
	idx := NewCompositeIndexer(s, r)
	t.Cleanup(func() { idx.Close() })

	kid, err := r.InternKey("kind")
	if err != nil {
		t.Fatal(err)
	}
	tag, err := r.InternTag("kind", "doc")
	if err != nil {
		t.Fatal(err)
	}

	v := vector.QuantizeSQ8([]float32{1, 0, 0, 0})
	e := &core.Edge{
		ID:      42,
		Source:  1,
		Target:  2,
		Vector:  v,
		ValidTo: core.CurrentValidTo,
		AttrIDs: []uint32{tag},
	}
	if err := idx.AddEdge(e); err != nil {
		t.Fatal(err)
	}

	out, err := idx.VectorSearch([]float32{1, 0, 0, 0}, 5, vector.NoTemporalFilter, map[uint32]string{kid: "doc"})
	if err != nil {
		t.Fatal(err)
	}
	if len(out) != 1 || out[0].ID != 42 {
		t.Fatalf("vector search: %+v", out)
	}

	out2, err := idx.VectorSearch([]float32{1, 0, 0, 0}, 5, vector.NoTemporalFilter, map[uint32]string{kid: "other"})
	if err != nil {
		t.Fatal(err)
	}
	if len(out2) != 0 {
		t.Fatalf("expected empty, got %+v", out2)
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
