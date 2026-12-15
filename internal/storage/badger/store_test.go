package badger

import (
	"bytes"
	"math/rand"
	"reflect"
	"testing"
	"time"

	"github.com/chronodb-oss/chronodb/internal/core"
)

func tempStore(t *testing.T) *Store {
	t.Helper()
	dir := t.TempDir()
	s, err := Open(dir)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	t.Cleanup(func() {
		if err := s.Close(); err != nil {
			t.Errorf("close s: %v", err)
		}
	})
	return s
}

func randomEdge(rng *rand.Rand, id uint64) *core.Edge {
	vec := make([]int8, 128)
	for i := range vec {
		vec[i] = int8(rng.Intn(256) - 128)
	}
	payload := make([]byte, 64)
	rng.Read(payload)

	return &core.Edge{
		ID:        id,
		Source:    rng.Uint64() % 1000,
		Target:    rng.Uint64() % 1000,
		Relation:  uint16(rng.Intn(50)),
		Vector:    vec,
		CommitT:   time.Now().UnixNano(),
		ValidFrom: time.Now().Add(-time.Duration(rng.Intn(86400)) * time.Second).Unix(),
		ValidTo:   core.CurrentValidTo,
		AttrIDs:   []uint32{uint32(rng.Intn(100)), uint32(rng.Intn(100))},
		Payload:   payload,
	}
}

// TestPutGetSingleEdge verifies basic put/get for a single edge.
func TestPutGetSingleEdge(t *testing.T) {
	s := tempStore(t)

	edge := &core.Edge{
		ID:        1,
		Source:    10,
		Target:    20,
		Relation:  5,
		Vector:    []int8{-1, 0, 1, 127, -128},
		CommitT:   1700000000000000000,
		ValidFrom: 1699000000000000000,
		ValidTo:   core.CurrentValidTo,
		AttrIDs:   []uint32{0xCAFE},
		Payload:   []byte(`{"test":true}`),
	}

	if err := s.PutEdge(edge); err != nil {
		t.Fatalf("PutEdge: %v", err)
	}

	got, err := s.GetEdge(1)
	if err != nil {
		t.Fatalf("GetEdge: %v", err)
	}

	assertEdgesEqual(t, edge, got)
}

// TestGetEdgeNotFound verifies the error for a missing edge.
func TestGetEdgeNotFound(t *testing.T) {
	s := tempStore(t)
	_, err := s.GetEdge(999)
	if err != ErrEdgeNotFound {
		t.Fatalf("expected ErrEdgeNotFound, got: %v", err)
	}
}

// TestThousandEdgeRoundTrip inserts 1,000 edges and reads each back,
// asserting byte-for-byte equality through marshal/unmarshal.
func TestThousandEdgeRoundTrip(t *testing.T) {
	s := tempStore(t)
	rng := rand.New(rand.NewSource(42))

	edges := make([]*core.Edge, 1000)
	for i := 0; i < 1000; i++ {
		edges[i] = randomEdge(rng, uint64(i+1))
		if err := s.PutEdge(edges[i]); err != nil {
			t.Fatalf("PutEdge(%d): %v", i, err)
		}
	}

	for i, want := range edges {
		got, err := s.GetEdge(want.ID)
		if err != nil {
			t.Fatalf("GetEdge(%d): %v", i, err)
		}
		assertEdgesEqual(t, want, got)
	}
}

// TestAtomicFiveKeys verifies that PutEdge writes all 5 index keys per edge.
func TestAtomicFiveKeys(t *testing.T) {
	s := tempStore(t)

	edge := &core.Edge{
		ID:        42,
		Source:    100,
		Target:    200,
		Relation:  7,
		Vector:    []int8{1, 2, 3},
		CommitT:   5000,
		ValidFrom: 4000,
		ValidTo:   core.CurrentValidTo,
		Payload:   []byte("hello"),
	}

	if err := s.PutEdge(edge); err != nil {
		t.Fatalf("PutEdge: %v", err)
	}

	eKVs, err := s.ScanKeys(PrefixEdge, 0)
	if err != nil {
		t.Fatalf("scan e: %v", err)
	}
	if len(eKVs) != 1 {
		t.Errorf("expected 1 e: key, got %d", len(eKVs))
	}

	gKVs, err := s.ScanKeys(PrefixGraph, 0)
	if err != nil {
		t.Fatalf("scan g: %v", err)
	}
	if len(gKVs) != 1 {
		t.Errorf("expected 1 g: key, got %d", len(gKVs))
	}
	if len(gKVs[0].Value) != GraphValueSize {
		t.Fatalf("g: value size: want %d, got %d", GraphValueSize, len(gKVs[0].Value))
	}
	gotID, gotVF, gotVT := DecodeGraphValue(gKVs[0].Value)
	if gotID != 42 {
		t.Errorf("g: value EdgeID: want 42, got %d", gotID)
	}
	if gotVF != edge.ValidFrom {
		t.Errorf("g: value ValidFrom: want %d, got %d", edge.ValidFrom, gotVF)
	}
	if gotVT != edge.ValidTo {
		t.Errorf("g: value ValidTo: want %d, got %d", edge.ValidTo, gotVT)
	}

	rKVs, err := s.ScanKeys(PrefixReverseGraph, 0)
	if err != nil {
		t.Fatalf("scan r: %v", err)
	}
	if len(rKVs) != 1 {
		t.Errorf("expected 1 r: key, got %d", len(rKVs))
	}

	tKVs, err := s.ScanKeys(PrefixTemporal, 0)
	if err != nil {
		t.Fatalf("scan t: %v", err)
	}
	if len(tKVs) != 1 {
		t.Errorf("expected 1 t: key, got %d", len(tKVs))
	}

	cKVs, err := s.ScanKeys(PrefixCommit, 0)
	if err != nil {
		t.Fatalf("scan c: %v", err)
	}
	if len(cKVs) != 1 {
		t.Errorf("expected 1 c: key, got %d", len(cKVs))
	}
}

// TestGraphPrefixScan verifies prefix scanning for adjacency lookups.
func TestGraphPrefixScan(t *testing.T) {
	s := tempStore(t)

	sourceA := uint64(100)
	for i := uint64(1); i <= 5; i++ {
		e := &core.Edge{
			ID:        i,
			Source:    sourceA,
			Target:    200 + i,
			Relation:  3,
			CommitT:   int64(i * 1000),
			ValidFrom: int64(i * 1000),
			ValidTo:   core.CurrentValidTo,
		}
		if err := s.PutEdge(e); err != nil {
			t.Fatalf("PutEdge: %v", err)
		}
	}

	// Different source — should not appear in the scan
	other := &core.Edge{
		ID:        99,
		Source:    999,
		Target:    200,
		Relation:  3,
		CommitT:   1000,
		ValidFrom: 1000,
		ValidTo:   core.CurrentValidTo,
	}
	if err := s.PutEdge(other); err != nil {
		t.Fatalf("PutEdge(other): %v", err)
	}

	prefix := GraphPrefixForSource(sourceA)
	edges, err := s.ListEdgesByPrefix(prefix, 0)
	if err != nil {
		t.Fatalf("ListEdgesByPrefix: %v", err)
	}
	if len(edges) != 5 {
		t.Fatalf("expected 5 edges for source %d, got %d", sourceA, len(edges))
	}
	for _, e := range edges {
		if e.Source != sourceA {
			t.Errorf("expected source=%d, got %d", sourceA, e.Source)
		}
	}
}

// TestReverseGraphPrefixScan verifies reverse adjacency lookups.
func TestReverseGraphPrefixScan(t *testing.T) {
	s := tempStore(t)

	targetNode := uint64(500)
	for i := uint64(1); i <= 3; i++ {
		e := &core.Edge{
			ID:        i,
			Source:    i * 10,
			Target:    targetNode,
			Relation:  1,
			CommitT:   int64(i * 1000),
			ValidFrom: int64(i * 1000),
			ValidTo:   core.CurrentValidTo,
		}
		if err := s.PutEdge(e); err != nil {
			t.Fatalf("PutEdge: %v", err)
		}
	}

	prefix := ReverseGraphPrefixForTarget(targetNode)
	kvs, err := s.ScanKeys(prefix, 0)
	if err != nil {
		t.Fatalf("ScanKeys: %v", err)
	}
	if len(kvs) != 3 {
		t.Fatalf("expected 3 reverse edges for target %d, got %d", targetNode, len(kvs))
	}
}

// TestTemporalScanOrder verifies that temporal keys are returned in chronological order.
func TestTemporalScanOrder(t *testing.T) {
	s := tempStore(t)

	timestamps := []int64{3000, 1000, 5000, 2000, 4000}
	for i, ts := range timestamps {
		e := &core.Edge{
			ID:        uint64(i + 1),
			Source:    1,
			Target:    2,
			Relation:  0,
			CommitT:   ts,
			ValidFrom: ts,
			ValidTo:   core.CurrentValidTo,
		}
		if err := s.PutEdge(e); err != nil {
			t.Fatalf("PutEdge: %v", err)
		}
	}

	kvs, err := s.ScanKeys(PrefixTemporal, 0)
	if err != nil {
		t.Fatalf("ScanKeys: %v", err)
	}
	if len(kvs) != 5 {
		t.Fatalf("expected 5 temporal keys, got %d", len(kvs))
	}

	var prev int64
	for i, kv := range kvs {
		vf, _ := DecodeTemporalKey(kv.Key)
		if i > 0 && vf < prev {
			t.Errorf("temporal keys not in order: %d came after %d", vf, prev)
		}
		prev = vf
	}
}

// TestScanKeysWithLimit verifies the limit parameter.
func TestScanKeysWithLimit(t *testing.T) {
	s := tempStore(t)

	for i := uint64(1); i <= 10; i++ {
		e := &core.Edge{
			ID:        i,
			Source:    1,
			Target:    i,
			Relation:  0,
			CommitT:   int64(i),
			ValidFrom: int64(i),
			ValidTo:   core.CurrentValidTo,
		}
		if err := s.PutEdge(e); err != nil {
			t.Fatalf("PutEdge: %v", err)
		}
	}

	kvs, err := s.ScanKeys(PrefixEdge, 3)
	if err != nil {
		t.Fatalf("ScanKeys: %v", err)
	}
	if len(kvs) != 3 {
		t.Fatalf("expected 3 keys with limit=3, got %d", len(kvs))
	}
}

// BenchmarkPutEdge measures write throughput (single edge, includes all 5 keys).
func BenchmarkPutEdge(b *testing.B) {
	dir := b.TempDir()
	s, err := Open(dir)
	if err != nil {
		b.Fatalf("Open: %v", err)
	}
	defer func() {
		if err := s.Close(); err != nil {
			b.Errorf("close s: %v", err)
		}
	}()

	rng := rand.New(rand.NewSource(42))
	edge := randomEdge(rng, 0)

	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		edge.ID = uint64(i + 1)
		if err := s.PutEdge(edge); err != nil {
			b.Fatalf("PutEdge: %v", err)
		}
	}
}

// BenchmarkGetEdge measures point-lookup latency.
func BenchmarkGetEdge(b *testing.B) {
	dir := b.TempDir()
	s, err := Open(dir)
	if err != nil {
		b.Fatalf("Open: %v", err)
	}
	defer func() {
		if err := s.Close(); err != nil {
			b.Errorf("close s: %v", err)
		}
	}()

	rng := rand.New(rand.NewSource(42))
	const n = 10000
	for i := uint64(1); i <= n; i++ {
		if err := s.PutEdge(randomEdge(rng, i)); err != nil {
			b.Fatalf("PutEdge: %v", err)
		}
	}

	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		id := uint64(i%n) + 1
		if _, err := s.GetEdge(id); err != nil {
			b.Fatalf("GetEdge: %v", err)
		}
	}
}

func assertEdgesEqual(t *testing.T, want, got *core.Edge) {
	t.Helper()
	if got.ID != want.ID {
		t.Errorf("ID: want %d, got %d", want.ID, got.ID)
	}
	if got.Source != want.Source {
		t.Errorf("Source: want %d, got %d", want.Source, got.Source)
	}
	if got.Target != want.Target {
		t.Errorf("Target: want %d, got %d", want.Target, got.Target)
	}
	if got.Relation != want.Relation {
		t.Errorf("Relation: want %d, got %d", want.Relation, got.Relation)
	}
	if got.CommitT != want.CommitT {
		t.Errorf("CommitT: want %d, got %d", want.CommitT, got.CommitT)
	}
	if got.ValidFrom != want.ValidFrom {
		t.Errorf("ValidFrom: want %d, got %d", want.ValidFrom, got.ValidFrom)
	}
	if got.ValidTo != want.ValidTo {
		t.Errorf("ValidTo: want %d, got %d", want.ValidTo, got.ValidTo)
	}
	if !reflect.DeepEqual(got.AttrIDs, want.AttrIDs) {
		t.Errorf("AttrIDs: want %v, got %v", want.AttrIDs, got.AttrIDs)
	}
	if len(got.Vector) != len(want.Vector) {
		t.Fatalf("Vector length: want %d, got %d", len(want.Vector), len(got.Vector))
	}
	for i := range want.Vector {
		if got.Vector[i] != want.Vector[i] {
			t.Errorf("Vector[%d]: want %d, got %d", i, want.Vector[i], got.Vector[i])
		}
	}
	if !bytes.Equal(got.Payload, want.Payload) {
		t.Errorf("Payload mismatch: want len=%d, got len=%d", len(want.Payload), len(got.Payload))
	}
}

func TestStreamEdgesAfterCommit(t *testing.T) {
	s := tempStore(t)
	for _, ct := range []int64{10, 20, 30} {
		e := &core.Edge{
			ID: uint64(ct), Source: 1, Target: 2, Relation: 0,
			Vector: []int8{1, 2, 3}, CommitT: ct,
			ValidFrom: 0, ValidTo: core.CurrentValidTo,
		}
		if err := s.PutEdge(e); err != nil {
			t.Fatal(err)
		}
	}
	var seen []int64
	err := s.StreamEdgesAfterCommit(20, func(e *core.Edge) error {
		seen = append(seen, e.CommitT)
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(seen) != 1 || seen[0] != 30 {
		t.Fatalf("want [30], got %v", seen)
	}
}
