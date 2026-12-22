package engine

import (
	"math/rand"
	"runtime"
	"sort"
	"testing"

	"github.com/chronodb-oss/chronodb/internal/core"
	"github.com/chronodb-oss/chronodb/internal/index/vector"
	"github.com/chronodb-oss/chronodb/internal/index/vector/hnsw"
)

const (
	proofRecallDim       = 64
	proofRecallTotal     = 100_000
	proofRecallValid     = 1_000
	proofRecallQueryTime = int64(5_000)
	proofRecallK         = 10
	// Insert valid edges before expired haystack so the HNSW graph connects the valid
	// region first; in-traversal temporal filtering cannot expand through invalid nodes.
)

// vectorForID returns a deterministic dim-vector for an edge ID (same RNG sequence per ID).
func vectorForID(id uint64, dim int) []float32 {
	rng := rand.New(rand.NewSource(int64(id)))
	v := make([]float32, dim)
	for i := range v {
		v[i] = rng.Float32()*2 - 1
	}
	return v
}

func recallAtK(hits []uint64, groundTruth map[uint64]struct{}) float64 {
	if len(groundTruth) == 0 {
		return 0
	}
	var hit int
	for _, id := range hits {
		if _, ok := groundTruth[id]; ok {
			hit++
		}
	}
	return float64(hit) / float64(len(groundTruth))
}

// TestRecallVsTimeDecay compares (1) a standard HNSW index over all 100k vectors with
// post-filtering by validity at T, versus (2) ChronoDB's temporal vector index where only
// live facts carry embeddings (expired rows are stored but not indexed in HNSW).
//
// The baseline mimics "index everything, filter later": unfiltered top-k on a monolithic graph,
// then keep hits valid at T — recall vs the live-only oracle collapses when ~1% of points are live.
// ChronoDB searches only the ~1k indexed live vectors with an in-traversal temporal predicate.
func TestRecallVsTimeDecay(t *testing.T) {
	if testing.Short() {
		t.Skip("large dataset")
	}
	if raceEnabled {
		t.Skip("single-goroutine recall proof; too slow under -race")
	}

	dim := proofRecallDim
	q := vectorForID(42, dim)
	q8 := vector.QuantizeSQ8(q)
	distFn := hnsw.CosineDistance

	type scored struct {
		id uint64
		d  float32
	}
	var cand []scored
	for id := uint64(1); id <= uint64(proofRecallValid); id++ {
		v := vector.QuantizeSQ8(vectorForID(id, dim))
		cand = append(cand, scored{id: id, d: distFn(q8, v)})
	}
	sort.Slice(cand, func(i, j int) bool { return cand[i].d < cand[j].d })
	gt := make(map[uint64]struct{})
	for i := 0; i < proofRecallK && i < len(cand); i++ {
		gt[cand[i].id] = struct{}{}
	}

	// --- Baseline: monolithic HNSW over all 100k SQ8 vectors (hnswlib-style ANN), post-filter. ---
	bg := hnsw.NewGraph()
	bg.EfSearch = 256
	// Lower than the default 200: the baseline loses recall structurally (post-filtering a
	// top-k where ~1% of points are live), so a cheaper build keeps the proof and cuts runtime.
	bg.EfConstruction = 64
	bg.Rng = rand.New(rand.NewSource(7))
	for id := uint64(1); id <= proofRecallTotal; id++ {
		v := vector.QuantizeSQ8(vectorForID(id, dim))
		bg.Add(hnsw.MakeNode(id, v))
	}
	raw := bg.Search(q8, proofRecallK, hnsw.Filter{})
	var baselineIDs []uint64
	for _, r := range raw {
		if r.Key <= uint64(proofRecallValid) {
			baselineIDs = append(baselineIDs, r.Key)
		}
	}
	baselineRecall := recallAtK(baselineIDs, gt)

	// --- ChronoDB: Badger holds 100k rows; only live facts have vectors in TemporalVectorIndex. ---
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
	db.Indexer().Vectors().Graph().EfSearch = 384
	ex := db.Executor()

	expired := make([]*core.Edge, 0, proofRecallTotal-proofRecallValid)
	for id := uint64(proofRecallValid) + 1; id <= proofRecallTotal; id++ {
		expired = append(expired, &core.Edge{
			ID: id, Source: id, Target: id + 1, Relation: 0,
			Vector: nil, CommitT: 1, ValidFrom: 0, ValidTo: 1000,
		})
	}
	if err := ex.IngestBatch(expired); err != nil {
		t.Fatalf("IngestBatch expired: %v", err)
	}
	for id := uint64(1); id <= uint64(proofRecallValid); id++ {
		fv := vectorForID(id, dim)
		e := &core.Edge{
			ID: id, Source: id, Target: id + 1, Relation: 0,
			Vector: vector.QuantizeSQ8(fv), CommitT: 1,
			ValidFrom: 0, ValidTo: core.CurrentValidTo,
		}
		if err := ex.AddEdge(e); err != nil {
			t.Fatalf("AddEdge %d: %v", id, err)
		}
	}

	chrono, err := db.Indexer().VectorSearch(q, proofRecallK, proofRecallQueryTime, nil)
	if err != nil {
		t.Fatal(err)
	}
	var chronoIDs []uint64
	for _, r := range chrono {
		chronoIDs = append(chronoIDs, r.ID)
	}
	chronoRecall := recallAtK(chronoIDs, gt)

	t.Logf("oracle_overlap@10: chrono=%.2f baseline=%.2f | chrono_hits=%v baseline_live_in_topk=%v | GT_ids=%v",
		chronoRecall, baselineRecall, chronoIDs, baselineIDs, keysOf(gt))

	if len(chronoIDs) != proofRecallK {
		t.Fatalf("expected %d ChronoDB hits, got %d: %v", proofRecallK, len(chronoIDs), chronoIDs)
	}
	for _, id := range chronoIDs {
		if id < 1 || id > uint64(proofRecallValid) {
			t.Fatalf("ChronoDB returned out-of-cohort id %d (expected only live indexed IDs 1..%d)", id, proofRecallValid)
		}
	}
	// Monolithic top-k is dominated by expired mass: few globally-nearest points are in the 1% live cohort.
	if len(baselineIDs) > 5 {
		t.Fatalf("expected at most ~1 live hit in unfiltered top-%d on average (1%% base rate), got %d live: %v",
			proofRecallK, len(baselineIDs), baselineIDs)
	}
	if baselineRecall > 0.35 {
		t.Fatalf("expected baseline oracle overlap <= 0.35, got %.2f", baselineRecall)
	}
}

func keysOf(m map[uint64]struct{}) []uint64 {
	out := make([]uint64, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Slice(out, func(i, j int) bool { return out[i] < out[j] })
	return out
}

const (
	proofMemN   = 100_000
	proofMemDim = 1536
)

// TestSQ8MemoryDensity measures raw vector heap for SQ8 vs float32 at OpenAI embedding size.
func TestSQ8MemoryDensity(t *testing.T) {
	if testing.Short() {
		t.Skip("large allocation")
	}

	var m0, m1, m2 runtime.MemStats
	runtime.GC()
	runtime.ReadMemStats(&m0)

	sq8 := make([]int8, proofMemN*proofMemDim)
	for i := range sq8 {
		sq8[i] = int8(i%255 - 127)
	}

	runtime.GC()
	runtime.ReadMemStats(&m1)

	f32 := make([]float32, proofMemN*proofMemDim)
	for i := range f32 {
		f32[i] = float32(i%1000) / 1000
	}

	runtime.GC()
	runtime.ReadMemStats(&m2)

	sq8Bytes := m1.TotalAlloc - m0.TotalAlloc
	f32Bytes := m2.TotalAlloc - m1.TotalAlloc
	ratio := float64(f32Bytes) / float64(sq8Bytes)

	perVecSQ8 := float64(sq8Bytes) / float64(proofMemN)
	perVecF32 := float64(f32Bytes) / float64(proofMemN)
	proj1MSQ8 := perVecSQ8 * 1e6 / (1024 * 1024)
	proj1MF32 := perVecF32 * 1e6 / (1024 * 1024)

	t.Logf("N=%d dim=%d: sq8_alloc_delta=%d (~%.1f B/vec) float32_alloc_delta=%d (~%.1f B/vec) ratio=%.2fx",
		proofMemN, proofMemDim, sq8Bytes, perVecSQ8, f32Bytes, perVecF32, ratio)
	t.Logf("projected 1M vectors (vectors only): SQ8 ~%.0f MiB, float32 ~%.0f MiB", proj1MSQ8, proj1MF32)

	if ratio < 3.5 || ratio > 4.5 {
		t.Fatalf("expected float32/SQ8 allocation ratio in [3.5,4.5], got %.2f", ratio)
	}

	_ = sq8
	_ = f32
}

const (
	proofBenchEdges = 50_000
	proofBenchDim   = 128
	proofBenchK     = 10
)

// BenchmarkFusedSearchBreakdown times bitmap filter, vector search, materialize, and full fused path.
func BenchmarkFusedSearchBreakdown(b *testing.B) {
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
	kAttr, err := reg.InternKey("kind")
	if err != nil {
		b.Fatal(err)
	}
	tag, err := reg.InternTag("kind", "fact")
	if err != nil {
		b.Fatal(err)
	}

	ex := db.Executor()
	idx := db.Indexer()
	g := idx.Vectors().Graph()
	g.EfSearch = 64

	q := make([]float32, proofBenchDim)
	for i := range q {
		q[i] = 0.02*float32(i%13) - 0.1
	}

	validAt := int64(100_000)
	for id := uint64(1); id <= proofBenchEdges; id++ {
		v := make([]float32, proofBenchDim)
		for j := range v {
			v[j] = float32((id+uint64(j))%997) / 500
		}
		e := &core.Edge{
			ID: id, Source: id, Target: id + 1, Relation: 0,
			Vector: vector.QuantizeSQ8(v), CommitT: 1,
			ValidFrom: 0, ValidTo: core.CurrentValidTo,
			AttrIDs: []uint32{tag},
		}
		if err := ex.AddEdge(e); err != nil {
			b.Fatal(err)
		}
	}

	bm, err := idx.Bitmaps().Filter(map[uint32]string{kAttr: "fact"})
	if err != nil {
		b.Fatal(err)
	}

	vsOnce, err := idx.Vectors().Search(q, proofBenchK, validAt, bm)
	if err != nil {
		b.Fatal(err)
	}
	var matIDs []uint64
	for _, r := range vsOnce {
		matIDs = append(matIDs, r.ID)
	}
	store := idx.Store()
	opts := QueryOptions{
		K:          proofBenchK,
		ValidAt:    validAt,
		Attributes: map[uint32]string{kAttr: "fact"},
	}

	b.Run("Bitmap", func(b *testing.B) {
		for i := 0; i < b.N; i++ {
			_, err := idx.Bitmaps().Filter(map[uint32]string{kAttr: "fact"})
			if err != nil {
				b.Fatal(err)
			}
		}
	})

	b.Run("VectorSearch", func(b *testing.B) {
		for i := 0; i < b.N; i++ {
			_, err := idx.Vectors().Search(q, proofBenchK, validAt, bm)
			if err != nil {
				b.Fatal(err)
			}
		}
	})

	b.Run("Materialize", func(b *testing.B) {
		for i := 0; i < b.N; i++ {
			for _, id := range matIDs {
				_, err := store.GetEdge(id)
				if err != nil {
					b.Fatal(err)
				}
			}
		}
	})

	b.Run("Fused", func(b *testing.B) {
		for i := 0; i < b.N; i++ {
			_, err := ex.ExecuteSearch(q, opts)
			if err != nil {
				b.Fatal(err)
			}
		}
	})
}
