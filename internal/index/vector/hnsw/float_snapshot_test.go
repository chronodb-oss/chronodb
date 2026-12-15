package hnsw

import (
	"bytes"
	"math/rand"
	"testing"
)

func TestFloatSnapshotRoundTripSearch(t *testing.T) {
	rng := rand.New(rand.NewSource(17))
	g := NewFloatGraph()
	g.Rng = rng
	const dim = 16
	q := make([]float32, dim)
	for i := range q {
		q[i] = rng.Float32()
	}
	for id := uint64(1); id <= 200; id++ {
		v := make([]float32, dim)
		for i := range v {
			v[i] = rng.Float32()
		}
		g.Add(MakeFloatNode(id, v))
	}
	g.Add(MakeFloatNode(501, append([]float32(nil), q...)))

	var buf bytes.Buffer
	if err := g.ExportSnapshot(&buf, 42); err != nil {
		t.Fatal(err)
	}
	g2, hdr, err := ImportFloatSnapshot(&buf)
	if err != nil {
		t.Fatal(err)
	}
	if hdr.LastCommitT != 42 {
		t.Fatalf("LastCommitT: %d", hdr.LastCommitT)
	}
	acceptAll := func(uint64) bool { return true }
	a := g.SearchFiltered(q, 5, acceptAll)
	b := g2.SearchFiltered(q, 5, acceptAll)
	if len(a) != len(b) {
		t.Fatalf("len %d vs %d", len(a), len(b))
	}
	for i := range a {
		if a[i].Key != b[i].Key || a[i].Distance != b[i].Distance {
			t.Fatalf("mismatch at %d: %+v vs %+v", i, a[i], b[i])
		}
	}
}

func TestFloatSnapshotEmpty(t *testing.T) {
	g := NewFloatGraph()
	var buf bytes.Buffer
	if err := g.ExportSnapshot(&buf, 0); err != nil {
		t.Fatal(err)
	}
	g2, _, err := ImportFloatSnapshot(&buf)
	if err != nil {
		t.Fatal(err)
	}
	if g2.Len() != 0 {
		t.Fatal("expected empty")
	}
}
