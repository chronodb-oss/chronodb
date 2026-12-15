package badger

import (
	"bytes"
	"errors"
	"testing"

	"github.com/chronodb-oss/chronodb/internal/core"
)

func versionOf(id uint64, commitT int64, vec int8, payload string) *core.Edge {
	return &core.Edge{
		ID: id, Source: 1, Target: 2, Relation: 3, CommitT: commitT,
		ValidTo: core.CurrentValidTo, Vector: []int8{vec, 1}, Payload: []byte(payload),
	}
}

func countKeys(t *testing.T, s *Store, prefix []byte) int {
	t.Helper()
	kvs, err := s.ScanKeys(prefix, 0)
	if err != nil {
		t.Fatal(err)
	}
	return len(kvs)
}

// A close repeats the vector and payload, so history must not store them twice.
func TestCloseStoresBodyOnce(t *testing.T) {
	s := tempStore(t)
	body := bytes.Repeat([]byte("x"), 10_000)
	e := versionOf(1, 10, 1, string(body))
	if err := s.PutEdge(e); err != nil {
		t.Fatal(err)
	}
	closed := *e
	closed.CommitT, closed.ValidTo = 20, 500
	if err := s.PutEdge(&closed); err != nil {
		t.Fatal(err)
	}
	kvs, err := s.ScanKeys(PrefixVersion, 0)
	if err != nil {
		t.Fatal(err)
	}
	if len(kvs) != 1 || len(kvs[0].Value) > 200 {
		t.Fatalf("history uses %d rows, first is %d bytes", len(kvs), len(kvs[0].Value))
	}
	got, err := s.GetEdgeAsOf(1, 15)
	if err != nil {
		t.Fatal(err)
	}
	assertEdgesEqual(t, e, got)
}

// One commit that writes the same ID twice keeps only the last copy, and the version before it
// must not depend on the copy that was dropped.
func TestRepeatedIDInOneCommit(t *testing.T) {
	s := tempStore(t)
	first := versionOf(1, 10, 1, "first")
	if err := s.PutEdge(first); err != nil {
		t.Fatal(err)
	}
	dropped, last := versionOf(1, 20, 1, "first"), versionOf(1, 20, 9, "last")
	last.Target = 7
	if _, err := s.PutEdges([]*core.Edge{dropped, last}); err != nil {
		t.Fatal(err)
	}
	vs, err := s.History(1)
	if err != nil {
		t.Fatal(err)
	}
	if len(vs) != 2 || vs[0].SupersededT != 20 || vs[1].SupersededT != 0 {
		t.Fatalf("history: %+v", vs)
	}
	assertEdgesEqual(t, first, vs[0].Edge)
	assertEdgesEqual(t, last, vs[1].Edge)
	if n := countKeys(t, s, PrefixPastGraph); n != 1 {
		t.Errorf("%d past adjacency keys, want 1", n)
	}
}

func TestPutEdgesSplitsButAtomicRefuses(t *testing.T) {
	s := tempStore(t)
	big := bytes.Repeat([]byte("x"), 200_000)
	edges := make([]*core.Edge, 100) // 20 MB: above Badger's transaction limit
	for i := range edges {
		edges[i] = versionOf(uint64(i+1), 10, 1, string(big))
	}
	if _, err := s.PutEdgesAtomic(edges); !errors.Is(err, ErrBatchTooLarge) {
		t.Fatalf("atomic write of an oversized batch: %v", err)
	}
	if n := countKeys(t, s, PrefixEdge); n != 0 {
		t.Fatalf("refused batch left %d edges", n)
	}
	prevs, err := s.PutEdges(edges)
	if err != nil || len(prevs) != len(edges) {
		t.Fatalf("PutEdges: %d edges, %v", len(prevs), err)
	}
	if n := countKeys(t, s, PrefixEdge); n != len(edges) {
		t.Fatalf("stored %d edges, want %d", n, len(edges))
	}
	if _, err := s.PutEdges([]*core.Edge{versionOf(1, 5, 1, "")}); !errors.Is(err, ErrCommitOrder) {
		t.Fatalf("write in the past: %v", err)
	}
}

// Erasing must leave nothing behind, however long the history and wherever the edge pointed.
func TestDeleteErasesLongHistory(t *testing.T) {
	s := tempStore(t)
	const versions = 9000
	edges := make([]*core.Edge, versions)
	for i := range edges {
		edges[i] = versionOf(1, int64(i+1), 1, "p")
		edges[i].Target = uint64(i % 5)
	}
	if _, err := s.PutEdges(edges); err != nil {
		t.Fatal(err)
	}
	if _, err := s.RetractEdge(1, versions+1); err != nil {
		t.Fatal(err)
	}
	if _, ok, err := s.DeleteEdge(1); err != nil || !ok {
		t.Fatalf("delete: %v %v", ok, err)
	}
	if n := countKeys(t, s, nil); n != 0 {
		t.Errorf("%d keys survive the erase", n)
	}
	if _, ok, err := s.DeleteEdge(1); err != nil || ok {
		t.Errorf("second delete: %v %v", ok, err)
	}
}
