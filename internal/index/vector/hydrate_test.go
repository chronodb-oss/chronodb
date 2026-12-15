package vector

import (
	"testing"

	"github.com/chronodb-oss/chronodb/internal/core"
	"github.com/chronodb-oss/chronodb/internal/storage/badger"
)

func TestHydrateFromBadger(t *testing.T) {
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

	v := QuantizeSQ8([]float32{0.25, -0.5, 0.75, 0})
	e := &core.Edge{
		ID: 1, Source: 1, Target: 2,
		Vector: v, ValidFrom: 0, ValidTo: core.CurrentValidTo,
	}
	if err := s.PutEdge(e); err != nil {
		t.Fatal(err)
	}

	idx := NewTemporalVectorIndex()
	if err := Hydrate(s, idx); err != nil {
		t.Fatal(err)
	}
	q := []float32{0.25, -0.5, 0.75, 0}
	res, err := idx.Search(q, 3, NoTemporalFilter, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(res) != 1 || res[0].ID != 1 {
		t.Fatalf("hydrate search: %+v", res)
	}
}
