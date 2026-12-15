package hnsw

import (
	"bytes"
	"math/rand"
	"testing"
)

func TestSnapshotRoundTripSearch(t *testing.T) {
	rng := rand.New(rand.NewSource(17))
	g := NewGraph()
	g.Rng = rng
	const dim = 16
	q := randVec(rng, dim)
	for id := uint64(1); id <= 200; id++ {
		g.Add(MakeNode(id, randVec(rng, dim)))
	}
	g.Add(MakeNode(501, append([]int8(nil), q...)))

	var buf bytes.Buffer
	if err := g.ExportSnapshot(&buf, 42); err != nil {
		t.Fatal(err)
	}
	g2, hdr, err := ImportSnapshot(&buf)
	if err != nil {
		t.Fatal(err)
	}
	if hdr.LastCommitT != 42 {
		t.Fatalf("LastCommitT: %d", hdr.LastCommitT)
	}
	a := g.SearchWithDistance(q, 5)
	b := g2.SearchWithDistance(q, 5)
	if len(a) != len(b) {
		t.Fatalf("len %d vs %d", len(a), len(b))
	}
	for i := range a {
		if a[i].Key != b[i].Key || a[i].Distance != b[i].Distance {
			t.Fatalf("mismatch at %d: %+v vs %+v", i, a[i], b[i])
		}
	}
}

func TestSnapshotEmpty(t *testing.T) {
	g := NewGraph()
	var buf bytes.Buffer
	if err := g.ExportSnapshot(&buf, 0); err != nil {
		t.Fatal(err)
	}
	g2, _, err := ImportSnapshot(&buf)
	if err != nil {
		t.Fatal(err)
	}
	if g2.Len() != 0 {
		t.Fatal("expected empty")
	}
}

func TestSnapshotHeaderCRCCorrupt(t *testing.T) {
	g := NewGraph()
	g.Add(MakeNode(1, []int8{1, 2, 3}))
	var buf bytes.Buffer
	_ = g.ExportSnapshot(&buf, 0)
	b := buf.Bytes()
	b[10] ^= 0xff
	_, _, err := ImportSnapshot(bytes.NewReader(b))
	if err == nil {
		t.Fatal("expected error")
	}
}
