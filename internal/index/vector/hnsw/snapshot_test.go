package hnsw

import (
	"bytes"
	"encoding/binary"
	"errors"
	"hash/crc32"
	"math/rand"
	"testing"
)

func snapshotOf[T Elem](t *testing.T, g *Index[T]) []byte {
	t.Helper()
	var buf bytes.Buffer
	if err := g.WriteSnapshot(&buf); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func TestSnapshotEmpty(t *testing.T) {
	g, fg, err := ReadSnapshot(bytes.NewReader(snapshotOf(t, NewGraph())))
	if err != nil || g == nil || fg != nil || g.Len() != 0 {
		t.Fatalf("got %v, %v, %v", g, fg, err)
	}
	g.Add(MakeNode(1, []int8{1, 2}))
	if g.Len() != 1 {
		t.Fatal("an imported empty index must accept vectors")
	}
}

func TestSnapshotRejectsOtherFormats(t *testing.T) {
	for _, data := range []string{"", "CH", "CHv2 older int8 graph", "CHvf older float graph"} {
		if _, _, err := ReadSnapshot(bytes.NewReader([]byte(data))); !errors.Is(err, ErrSnapshotFormat) {
			t.Errorf("%q: err = %v", data, err)
		}
	}
}

// churned returns a small index that has groups, dead nodes, and free slots.
func churned(r *rand.Rand) *Graph {
	g := NewGraph()
	g.Rng, g.M, g.EfConstruction = r, 4, 20
	for key := range uint64(400) {
		g.Add(MakeNode(key, clustered[int8](r, 4)))
	}
	for key := range uint64(150) {
		g.Delete(key)
	}
	return g
}

func TestSnapshotDetectsDamage(t *testing.T) {
	r := rand.New(rand.NewSource(1))
	data := snapshotOf(t, churned(r))
	for range 300 {
		bad := bytes.Clone(data)
		bad[r.Intn(len(bad))] ^= byte(1 + r.Intn(255))
		if _, _, err := ReadSnapshot(bytes.NewReader(bad)); err == nil {
			t.Fatal("a changed byte went unnoticed")
		}
		if _, _, err := ReadSnapshot(bytes.NewReader(data[:r.Intn(len(data))])); err == nil {
			t.Fatal("a truncated snapshot went unnoticed")
		}
	}
}

// A snapshot can be uploaded over gRPC, so one with valid checksums may still hold nonsense.
func TestSnapshotWithValidChecksumsCannotPanic(t *testing.T) {
	r := rand.New(rand.NewSource(2))
	const header = 24
	if n := binary.Size(snapshotHeader{}); n != header {
		t.Fatalf("header is %d bytes", n)
	}
	accepted := 0
	for seed := range int64(6) {
		data := snapshotOf(t, churned(rand.New(rand.NewSource(seed))))
		for range 200 {
			bad := bytes.Clone(data)
			at := r.Intn(len(bad) - 4)
			bad[at] ^= byte(1 + r.Intn(255))
			binary.LittleEndian.PutUint32(bad[header:], crc32.ChecksumIEEE(bad[:header]))
			binary.LittleEndian.PutUint32(bad[len(bad)-4:], crc32.ChecksumIEEE(bad[header+4:len(bad)-4]))
			g, _, err := ReadSnapshot(bytes.NewReader(bad))
			if err != nil || g == nil {
				continue
			}
			accepted++
			g.walk(make([]int8, g.Dims()), 5, nil, 1<<30)
			for key := range uint64(400) {
				g.Delete(key)
			}
		}
	}
	if accepted == 0 {
		t.Fatal("no damaged snapshot was accepted, so the test shows nothing")
	}
}
