package engine

import (
	"math/rand"
	"runtime"
	"testing"
	"time"

	"github.com/chronodb-oss/chronodb/internal/core"
	"github.com/chronodb-oss/chronodb/internal/index/vector"
)

func TestNeedleInHaystackTemporalAndFused(t *testing.T) {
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
	kSource, err := reg.InternKey("source")
	if err != nil {
		t.Fatal(err)
	}
	_, err = reg.InternTag("source", "human")
	if err != nil {
		t.Fatal(err)
	}
	_, err = reg.InternTag("source", "sensor")
	if err != nil {
		t.Fatal(err)
	}
	_, err = reg.InternTag("type", "log")
	if err != nil {
		t.Fatal(err)
	}

	// Import memory for MockEmbedder — test in engine package: duplicate minimal embed logic via same vectors
	// Use fixed float patterns for needle vs distractor
	dim := 32
	needleVec := make([]float32, dim)
	for i := range needleVec {
		needleVec[i] = 0.42
	}
	distractorVec := make([]float32, dim)
	for i := range distractorVec {
		distractorVec[i] = -0.42
	}

	ex := db.Executor()
	rng := rand.New(rand.NewSource(42))
	T1, T2 := int64(1_000), int64(5_000)
	T3, T4 := int64(20_000), int64(25_000)

	noise := 500
	for i := 0; i < noise; i++ {
		v := make([]float32, dim)
		for j := range v {
			v[j] = rng.Float32()*2 - 1
		}
		kind := "sensor"
		if i%3 == 0 {
			kind = "human"
		}
		tagK, _ := reg.InternTag("source", kind)
		tagT, _ := reg.InternTag("type", "log")
		e := &core.Edge{
			ID:        uint64(10 + i),
			Source:    100,
			Target:    uint64(200 + i),
			Relation:  1,
			Vector:    vector.QuantizeSQ8(v),
			CommitT:   1,
			ValidFrom: 0,
			ValidTo:   core.CurrentValidTo,
			AttrIDs:   []uint32{tagK, tagT},
			Payload:   []byte("noise"),
		}
		if err := ex.AddEdge(e); err != nil {
			t.Fatal(err)
		}
	}

	needleID := uint64(900_001)
	tagHuman, _ := reg.InternTag("source", "human")
	needle := &core.Edge{
		ID: needleID, Source: 1, Target: 2, Relation: 1,
		Vector:    vector.QuantizeSQ8(needleVec),
		CommitT:   2,
		ValidFrom: T1,
		ValidTo:   T2,
		AttrIDs:   []uint32{tagHuman},
		Payload:   []byte("The secret password is ChronoFoundation"),
	}
	if err := ex.AddEdge(needle); err != nil {
		t.Fatal(err)
	}

	distractorID := uint64(900_002)
	distractor := &core.Edge{
		ID: distractorID, Source: 3, Target: 4, Relation: 1,
		Vector:    vector.QuantizeSQ8(distractorVec),
		CommitT:   2,
		ValidFrom: T3,
		ValidTo:   T4,
		AttrIDs:   []uint32{tagHuman},
		Payload:   []byte("The secret password is ExpiredToken"),
	}
	if err := ex.AddEdge(distractor); err != nil {
		t.Fatal(err)
	}

	// Pure semantic (no temporal): expect one of the two password-like edges in top-1 if vectors dominate
	res0, err := ex.ExecuteSearch(needleVec, QueryOptions{K: 1, ValidAt: vector.NoTemporalFilter})
	if err != nil {
		t.Fatal(err)
	}
	if len(res0.Hits) < 1 {
		t.Fatal("expected top-1 semantic hit")
	}

	// Temporal snapshot: between T1 and T2 -> needle only
	mid := (T1 + T2) / 2
	res1, err := ex.ExecuteSearch(needleVec, QueryOptions{K: 1, ValidAt: mid})
	if err != nil {
		t.Fatal(err)
	}
	if len(res1.Hits) != 1 || res1.Hits[0].Edge.ID != needleID {
		t.Fatalf("temporal snapshot: want needle %d, got %+v", needleID, res1.Hits)
	}

	// Temporal exclusion: after T2, before T3 — neither password edge valid
	between := (T2 + T3) / 2
	res2, err := ex.ExecuteSearch(needleVec, QueryOptions{K: 3, ValidAt: between})
	if err != nil {
		t.Fatal(err)
	}
	for _, h := range res2.Hits {
		if h.Edge.ID == needleID || h.Edge.ID == distractorID {
			t.Fatalf("exclusion failed: got edge %d", h.Edge.ID)
		}
	}

	// Fused attribute: human + temporal window -> needle
	res3, err := ex.ExecuteSearch(needleVec, QueryOptions{
		K:          1,
		ValidAt:    mid,
		Attributes: map[uint32]string{kSource: "human"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(res3.Hits) != 1 || res3.Hits[0].Edge.ID != needleID {
		t.Fatalf("fused: want needle, got %+v", res3.Hits)
	}
}

// TestRepeatedFusedSearchRecall runs many sequential fused queries while the Badger store
// holds many edges but only one edge carries a vector. Vector index skips empty vectors, so
// HNSW has a single node and must return it deterministically (ANN recall is not under test here).
func TestRepeatedFusedSearchRecall(t *testing.T) {
	if testing.Short() {
		t.Skip("short mode")
	}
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

	dim := 16
	qv := make([]float32, dim)
	qv[0] = 1
	vq := vector.QuantizeSQ8(qv)
	ex := db.Executor()
	needle := &core.Edge{
		ID: 1, Source: 1, Target: 2, Relation: 0,
		Vector: vq, CommitT: 1, ValidFrom: 100, ValidTo: 9000,
	}
	if err := ex.AddEdge(needle); err != nil {
		t.Fatal(err)
	}
	for i := 2; i <= 2000; i++ {
		e := &core.Edge{
			ID: uint64(i), Source: 10, Target: uint64(100 + i), Relation: 1,
			Vector: nil, CommitT: 1, ValidFrom: 50, ValidTo: 8000,
		}
		if err := ex.AddEdge(e); err != nil {
			t.Fatal(err)
		}
	}
	if db.Indexer().Vectors().Graph().Len() != 1 {
		t.Fatalf("vector index: want 1 SQ8 node, got %d", db.Indexer().Vectors().Graph().Len())
	}

	for i := 0; i < 30; i++ {
		res, err := ex.ExecuteSearch(qv, QueryOptions{K: 1, ValidAt: 500})
		if err != nil {
			t.Fatal(err)
		}
		if len(res.Hits) != 1 || res.Hits[0].Edge.ID != 1 {
			t.Fatalf("iteration %d: want id 1, got %+v", i, res.Hits)
		}
		time.Sleep(time.Millisecond)
	}
}

func BenchmarkFusedSearchLatency(b *testing.B) {
	dir := b.TempDir()
	db, err := Open(dir)
	if err != nil {
		b.Fatal(err)
	}
	defer func() {
		if err := db.Close(); err != nil {
			b.Errorf("close db: %v", err)
		}
	}()
	reg := db.Registry()
	k, _ := reg.InternKey("t")
	_, _ = reg.InternTag("t", "v")
	ex := db.Executor()
	dim := 64
	qv := make([]float32, dim)
	for i := range qv {
		qv[i] = 0.01 * float32(i)
	}
	for i := 1; i <= 5000; i++ {
		v := make([]float32, dim)
		for j := range v {
			v[j] = float32(i+j%7) / 100
		}
		tag, _ := reg.InternTag("t", "v")
		e := &core.Edge{
			ID: uint64(i), Source: 1, Target: uint64(i + 10), Relation: 1,
			Vector: vector.QuantizeSQ8(v), CommitT: 1, ValidFrom: 0, ValidTo: core.CurrentValidTo,
			AttrIDs: []uint32{tag},
		}
		if err := ex.AddEdge(e); err != nil {
			b.Fatal(err)
		}
	}
	opts := QueryOptions{K: 10, ValidAt: 5000, Attributes: map[uint32]string{k: "v"}}
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		_, err := ex.ExecuteSearch(qv, opts)
		if err != nil {
			b.Fatal(err)
		}
	}
}

func TestMemoryDeltaSQ8Footprint(t *testing.T) {
	var m0, m1 runtime.MemStats
	runtime.GC()
	runtime.ReadMemStats(&m0)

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
	ex := db.Executor()
	dim := 128
	n := 2000
	for i := 1; i <= n; i++ {
		v := make([]float32, dim)
		for j := range v {
			v[j] = float32(i*j%1000) / 1000
		}
		e := &core.Edge{
			ID: uint64(i), Source: 1, Target: 2, Relation: 0,
			Vector: vector.QuantizeSQ8(v), CommitT: 1, ValidFrom: 0, ValidTo: core.CurrentValidTo,
		}
		if err := ex.AddEdge(e); err != nil {
			t.Fatal(err)
		}
	}
	runtime.GC()
	runtime.ReadMemStats(&m1)
	alloc := m1.TotalAlloc - m0.TotalAlloc
	t.Logf("edges=%d dim=%d total_alloc_delta=%d bytes (~%.2f MB)", n, dim, alloc, float64(alloc)/(1024*1024))
}
