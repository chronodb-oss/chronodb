package engine

import (
	"fmt"
	"testing"

	"github.com/chronodb-oss/chronodb/internal/core"
	"github.com/chronodb-oss/chronodb/internal/index/vector"
)

func TestExecutorFusedSearchAndExpand(t *testing.T) {
	dir := t.TempDir()
	db, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := db.Close(); err != nil {
			t.Errorf("close db: %v", err)
		}
	}()

	reg := db.Registry()
	kType, err := reg.InternKey("type")
	if err != nil {
		t.Fatal(err)
	}
	tagHuman, err := reg.InternTag("type", "human")
	if err != nil {
		t.Fatal(err)
	}
	_, err = reg.InternTag("type", "sensor")
	if err != nil {
		t.Fatal(err)
	}

	dim := 8
	qv := make([]float32, dim)
	for i := range qv {
		qv[i] = 0.1
	}
	vHuman := vector.QuantizeSQ8(qv)
	qv2 := make([]float32, dim)
	for i := range qv2 {
		qv2[i] = -0.9
	}
	vSensor := vector.QuantizeSQ8(qv2)

	ex := db.Executor()
	now := int64(1000)
	e1 := &core.Edge{
		ID: 1, Source: 10, Target: 11, Relation: 1,
		Vector: vHuman, CommitT: now, ValidFrom: 500, ValidTo: 2000,
		AttrIDs: []uint32{tagHuman}, Payload: []byte("a"),
	}
	e2 := &core.Edge{
		ID: 2, Source: 10, Target: 12, Relation: 1,
		Vector: vSensor, CommitT: now, ValidFrom: 500, ValidTo: 2000,
		AttrIDs: []uint32{mustTag(t, reg, "type", "sensor")},
		Payload: []byte("b"),
	}
	if err := ex.AddEdge(e1); err != nil {
		t.Fatal(err)
	}
	if err := ex.AddEdge(e2); err != nil {
		t.Fatal(err)
	}
	// Graph link 10->20 for expansion test
	e3 := &core.Edge{
		ID: 3, Source: 10, Target: 20, Relation: 2,
		Vector: vector.QuantizeSQ8(make([]float32, dim)), CommitT: now, ValidFrom: 500, ValidTo: 2000,
		Payload: []byte("link"),
	}
	if err := ex.AddEdge(e3); err != nil {
		t.Fatal(err)
	}

	// Vector-only: both match roughly — at least one hit
	res, err := ex.ExecuteSearch(qv, QueryOptions{K: 5, ValidAt: 1000})
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Hits) < 1 {
		t.Fatalf("expected hits, got 0")
	}

	// Attribute filter: human only
	res2, err := ex.ExecuteSearch(qv, QueryOptions{
		K: 5, ValidAt: 1000,
		Attributes: map[uint32]string{kType: "human"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(res2.Hits) != 1 || res2.Hits[0].Edge.ID != 1 {
		t.Fatalf("want edge 1, got %+v", res2.Hits)
	}

	// Graph expand from hit
	res3, err := ex.ExecuteSearch(qv, QueryOptions{
		K: 2, ValidAt: 1000,
		Attributes:  map[uint32]string{kType: "human"},
		ExpandGraph: true,
		GraphDepth:  1,
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(res3.Expanded) < 1 {
		t.Fatalf("expected expanded edges, got 0")
	}
}

func mustTag(t *testing.T, reg interface {
	InternTag(key, val string) (uint32, error)
}, k, v string) uint32 {
	t.Helper()
	id, err := reg.InternTag(k, v)
	if err != nil {
		t.Fatal(err)
	}
	return id
}

func TestTemporalExclusion(t *testing.T) {
	dir := t.TempDir()
	db, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := db.Close(); err != nil {
			t.Errorf("close db: %v", err)
		}
	}()

	qv := []float32{1, 0, 0, 0}
	v := vector.QuantizeSQ8(qv)
	ex := db.Executor()
	e := &core.Edge{
		ID: 1, Source: 1, Target: 2, Relation: 0,
		Vector: v, CommitT: 1, ValidFrom: 100, ValidTo: 200,
	}
	if err := ex.AddEdge(e); err != nil {
		t.Fatal(err)
	}
	res, err := ex.ExecuteSearch(qv, QueryOptions{K: 5, ValidAt: 150})
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Hits) != 1 {
		t.Fatalf("in window: want 1 hit, got %d", len(res.Hits))
	}
	res2, err := ex.ExecuteSearch(qv, QueryOptions{K: 5, ValidAt: 500})
	if err != nil {
		t.Fatal(err)
	}
	if len(res2.Hits) != 0 {
		t.Fatalf("outside window: want 0 hits, got %+v", res2.Hits)
	}
}

// TestTemporalBoundaryHalfOpen pins [ValidFrom, ValidTo) in the vector layer, and that an edge
// closed at T and its successor opened at T are never both visible.
func TestTemporalBoundaryHalfOpen(t *testing.T) {
	db, err := Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := db.Close(); err != nil {
			t.Errorf("close: %v", err)
		}
	}()

	qv := []float32{1, 0, 0, 0}
	ex := db.Executor()
	for _, e := range []*core.Edge{
		{ID: 1, Source: 1, Target: 2, Vector: vector.QuantizeSQ8(qv), CommitT: 1, ValidFrom: 100, ValidTo: 200},
		{ID: 2, Source: 1, Target: 2, Vector: vector.QuantizeSQ8(qv), CommitT: 2, ValidFrom: 200, ValidTo: core.CurrentValidTo},
	} {
		if err := ex.AddEdge(e); err != nil {
			t.Fatal(err)
		}
	}
	for _, c := range []struct {
		at   int64
		want []uint64
	}{
		{99, nil},
		{100, []uint64{1}},
		{199, []uint64{1}},
		{200, []uint64{2}},
	} {
		res, err := ex.ExecuteSearch(qv, QueryOptions{K: 5, ValidAt: c.at})
		if err != nil {
			t.Fatal(err)
		}
		var got []uint64
		for _, h := range res.Hits {
			got = append(got, h.Edge.ID)
		}
		if fmt.Sprint(got) != fmt.Sprint(c.want) {
			t.Errorf("ValidAt=%d: hits %v, want %v", c.at, got, c.want)
		}
	}
}
