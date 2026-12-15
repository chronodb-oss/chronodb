package attribute

import (
	"testing"

	"github.com/chronodb-oss/chronodb/internal/core"
	"github.com/chronodb-oss/chronodb/internal/storage/badger"
)

func TestInternTagStable(t *testing.T) {
	s := testStore(t)
	r := NewRegistry(s)

	id1, err := r.InternTag("customer_type", "premium")
	if err != nil {
		t.Fatal(err)
	}
	id2, err := r.InternTag("customer_type", "premium")
	if err != nil {
		t.Fatal(err)
	}
	if id1 != id2 {
		t.Fatalf("expected same id, got %d vs %d", id1, id2)
	}
}

func TestInternKeyAndTagIDForKeyValue(t *testing.T) {
	s := testStore(t)
	r := NewRegistry(s)

	kid, err := r.InternKey("region")
	if err != nil {
		t.Fatal(err)
	}
	tid, err := r.InternTag("region", "us-east")
	if err != nil {
		t.Fatal(err)
	}
	got, ok := r.TagIDForKeyValue(kid, "us-east")
	if !ok || got != tid {
		t.Fatalf("TagIDForKeyValue: want %d, got %d ok=%v", tid, got, ok)
	}
}

func TestBitmapAddFilterRemove(t *testing.T) {
	s := testStore(t)
	r := NewRegistry(s)
	b := NewBitmapIndex(r, s)
	t.Cleanup(func() { b.Close() })

	kid, _ := r.InternKey("k")
	tPremium, _ := r.InternTag("k", "premium")
	tStandard, _ := r.InternTag("k", "standard")

	e1 := newEdge(1, 10, 20, []uint32{tPremium})
	e2 := newEdge(2, 10, 21, []uint32{tStandard})
	e3 := newEdge(3, 11, 22, []uint32{tPremium, tStandard})

	if err := s.PutEdge(e1); err != nil {
		t.Fatal(err)
	}
	if err := s.PutEdge(e2); err != nil {
		t.Fatal(err)
	}
	if err := s.PutEdge(e3); err != nil {
		t.Fatal(err)
	}
	if err := b.AddEdge(e1); err != nil {
		t.Fatal(err)
	}
	if err := b.AddEdge(e2); err != nil {
		t.Fatal(err)
	}
	if err := b.AddEdge(e3); err != nil {
		t.Fatal(err)
	}

	bm, err := b.Filter(map[uint32]string{kid: "premium"})
	if err != nil {
		t.Fatal(err)
	}
	if bm.GetCardinality() != 2 {
		t.Fatalf("premium count: want 2, got %d", bm.GetCardinality())
	}

	if err := b.RemoveEdge(e1); err != nil {
		t.Fatal(err)
	}
	bm2, err := b.Filter(map[uint32]string{kid: "premium"})
	if err != nil {
		t.Fatal(err)
	}
	if bm2.GetCardinality() != 1 {
		t.Fatalf("after remove: want 1, got %d", bm2.GetCardinality())
	}
}

func TestHydrate(t *testing.T) {
	dir := t.TempDir()
	s, err := badger.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := s.Close(); err != nil {
			t.Errorf("close s: %v", err)
		}
	}()

	r := NewRegistry(s)
	kb, err := r.InternKey("b")
	if err != nil {
		t.Fatal(err)
	}
	tc, err := r.InternTag("b", "c")
	if err != nil {
		t.Fatal(err)
	}
	_ = kb

	if err := s.Close(); err != nil {
		t.Fatalf("close s: %v", err)
	}

	s2, err := badger.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := s2.Close(); err != nil {
			t.Errorf("close s2: %v", err)
		}
	}()

	r2 := NewRegistry(s2)
	if err := r2.Hydrate(); err != nil {
		t.Fatal(err)
	}
	got, ok := r2.TagIDForKeyValue(1, "c")
	if !ok || got != tc {
		t.Fatalf("after hydrate TagIDForKeyValue: want tag %d ok=%v got %d", tc, ok, got)
	}
}

func testStore(t *testing.T) *badger.Store {
	t.Helper()
	dir := t.TempDir()
	s, err := badger.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := s.Close(); err != nil {
			t.Errorf("close s: %v", err)
		}
	})
	return s
}

func newEdge(id, src, tgt uint64, tags []uint32) *core.Edge {
	return &core.Edge{
		ID:      id,
		Source:  src,
		Target:  tgt,
		ValidTo: core.CurrentValidTo,
		AttrIDs: tags,
	}
}
