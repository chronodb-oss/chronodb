package memory

import (
	"testing"

	"github.com/chronodb-oss/chronodb/internal/engine"
	"github.com/chronodb-oss/chronodb/internal/index/vector"
)

func TestStoreAndRecall(t *testing.T) {
	dir := t.TempDir()
	db, err := engine.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := db.Close(); err != nil {
			t.Errorf("close db: %v", err)
		}
	}()

	kw := map[string][]float32{
		"alpha": {0.9, 0.8, 0.7, 0.6},
	}
	emb := NewMockEmbedder(16, kw)
	mem := New(db, emb)

	id, err := mem.Store("hello alpha world", 1, 2, 1, map[string]string{"kind": "note"})
	if err != nil {
		t.Fatal(err)
	}
	if id != 1 {
		t.Fatalf("want id 1, got %d", id)
	}

	kKind, err := db.Registry().InternKey("kind")
	if err != nil {
		t.Fatal(err)
	}
	res, err := mem.Recall("query alpha", engine.QueryOptions{
		K:          5,
		ValidAt:    vector.NoTemporalFilter,
		Attributes: map[uint32]string{kKind: "note"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Hits) != 1 || res.Hits[0].Edge.ID != 1 {
		t.Fatalf("recall: %+v", res.Hits)
	}
}

func TestAttributeFilterHelper(t *testing.T) {
	dir := t.TempDir()
	db, err := engine.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := db.Close(); err != nil {
			t.Errorf("close db: %v", err)
		}
	}()
	if _, err := db.Registry().InternTag("x", "y"); err != nil {
		t.Fatal(err)
	}
	m, err := AttributeFilter(db, map[string]string{"x": "y"})
	if err != nil {
		t.Fatal(err)
	}
	if len(m) != 1 {
		t.Fatalf("map: %+v", m)
	}
}

func TestStoreInFloat32Database(t *testing.T) {
	cfg := vector.DefaultConfig()
	cfg.Type = vector.HNSW_FLAT
	db, err := engine.OpenWithConfig(t.TempDir(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	m := New(db, NewMockEmbedder(16, nil))
	id, err := m.Store("hello", 1, 2, 0, nil)
	if err != nil {
		t.Fatal(err)
	}
	res, err := m.Recall("hello", engine.QueryOptions{K: 1, ValidAt: vector.NoTemporalFilter})
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Hits) != 1 || res.Hits[0].Edge.ID != id {
		t.Errorf("recall = %+v, want edge %d", res.Hits, id)
	}
}
