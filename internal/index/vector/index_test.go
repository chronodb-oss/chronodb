package vector

import (
	"math/rand"
	"testing"

	"github.com/RoaringBitmap/roaring"
	"github.com/chronodb-oss/chronodb/internal/core"
)

func vec32(vals ...float32) []float32 { return vals }

func TestTemporalSearchFiltersByValidity(t *testing.T) {
	idx := NewTemporalVectorIndex()
	g := idx.Graph()
	g.Rng = rand.New(rand.NewSource(7))
	g.EfSearch = 64

	// Same direction so both are near query; temporal filter picks which survives.
	e1 := &core.Edge{
		ID:        1,
		Vector:    QuantizeSQ8(vec32(1, 0, 0, 0)),
		ValidFrom: 0,
		ValidTo:   1000,
	}
	e2 := &core.Edge{
		ID:        2,
		Vector:    QuantizeSQ8(vec32(1, 0, 0, 0)),
		ValidFrom: 2000,
		ValidTo:   3000,
	}
	if err := idx.Add(e1); err != nil {
		t.Fatal(err)
	}
	if err := idx.Add(e2); err != nil {
		t.Fatal(err)
	}

	q := vec32(1, 0, 0, 0)
	at500, err := idx.Search(q, 5, 500, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(at500) != 1 || at500[0].ID != 1 {
		t.Fatalf("at 500: want edge 1, got %+v", at500)
	}
	at2500, err := idx.Search(q, 5, 2500, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(at2500) != 1 || at2500[0].ID != 2 {
		t.Fatalf("at 2500: want edge 2, got %+v", at2500)
	}
}

func TestSearchWithRoaringFilter(t *testing.T) {
	idx := NewTemporalVectorIndex()
	v1 := QuantizeSQ8(vec32(1, 0, 0))
	v2 := QuantizeSQ8(vec32(0, 1, 0))
	if err := idx.Add(&core.Edge{ID: 10, Vector: v1, ValidTo: core.CurrentValidTo}); err != nil {
		t.Fatal(err)
	}
	if err := idx.Add(&core.Edge{ID: 20, Vector: v2, ValidTo: core.CurrentValidTo}); err != nil {
		t.Fatal(err)
	}
	bm := roaring.New()
	bm.Add(10)
	q := vec32(1, 0, 0)
	out, err := idx.Search(q, 5, NoTemporalFilter, bm)
	if err != nil {
		t.Fatal(err)
	}
	if len(out) != 1 || out[0].ID != 10 {
		t.Fatalf("want id 10, got %+v", out)
	}
}

func TestAddVectorFloatOnSQ8Index(t *testing.T) {
	idx := NewTemporalVectorIndex()
	fv := vec32(0.5, -0.25, 0, 0)
	if err := idx.Add(&core.Edge{ID: 1, VectorFloat: fv, ValidTo: core.CurrentValidTo}); err != nil {
		t.Fatal(err)
	}
	if idx.Graph() == nil || idx.Graph().Len() != 1 {
		t.Fatalf("want 1 SQ8 node, graph=%v len=%d", idx.Graph(), idx.Graph().Len())
	}
	q := vec32(0.5, -0.25, 0, 0)
	out, err := idx.Search(q, 3, NoTemporalFilter, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(out) < 1 || out[0].ID != 1 {
		t.Fatalf("want id 1 in results, got %+v", out)
	}
}

func TestDimMismatch(t *testing.T) {
	idx := NewTemporalVectorIndex()
	if err := idx.Add(&core.Edge{ID: 1, Vector: QuantizeSQ8(vec32(1, 0)), ValidTo: core.CurrentValidTo}); err != nil {
		t.Fatal(err)
	}
	_, err := idx.Search(vec32(1, 0, 0), 1, NoTemporalFilter, nil)
	if err == nil {
		t.Fatal("expected dim error")
	}
	if err := idx.Add(&core.Edge{ID: 2, Vector: QuantizeSQ8(vec32(1, 0, 0)), ValidTo: core.CurrentValidTo}); err == nil {
		t.Fatal("expected add dim error")
	}
}
