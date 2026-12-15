package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"strings"
	"time"

	"github.com/chronodb-oss/chronodb/internal/core"
	"github.com/chronodb-oss/chronodb/internal/engine"
	"github.com/chronodb-oss/chronodb/internal/index"
	"github.com/chronodb-oss/chronodb/internal/index/vector/hnsw"
	"github.com/chronodb-oss/chronodb/internal/storage/badger"
)

// demoTopK is large enough that approximate search is more likely to include a duplicate
// embedding; HNSW is not exact and small k makes "missing" duplicates common.
const demoTopK = 128

// annDiagnosticK: second-pass k if the synthetic id is missing from demoTopK (teaches ANN limits).
const annDiagnosticK = 800

// printShowMax limits console rows (ExecuteSearch may return demoTopK hits).
const printShowMax = 8

// syntheticClusterSize: duplicate 2026 edges with the same embedding so HNSW has more
// attachment points ("bridge") after bulk ingest — a single late node can be an isolated island.
const syntheticClusterSize = 5

// Sentinel to stop scanning edges once a suitable query vector is found.
var errStopScan = errors.New("stop edge scan")

// ValidAt for "2023 knowledge" slice (same era as bulk ingest).
const validAt2023 = DefaultValidFromUnix

// 2026-01-01 00:00:00 UTC
const validFrom2026 = int64(1767225600)

// RunShowcase inserts a synthetic 2026 "Starship" update and compares vector search at two ValidAt times.
// The query embedding is taken from a corpus row that mentions Starship/SpaceX if present; otherwise
// the first ingested row (shard contents vary — we cannot assume keywords exist in every Parquet file).
func RunShowcase(db *engine.DB) error {
	ex := db.Executor()
	store := db.Store()
	idx := db.Indexer()

	if fg := idx.Vectors().FloatGraph(); fg != nil {
		fmt.Printf("HNSW float: metric=%s EfSearch=%d efConstruction=%d M=%d nodes=%d dims=%d (IndexConfig; demo does not override EfSearch)\n",
			hnswMetricName(fg.Metric), fg.EfSearch, fg.EfConstruction, fg.M, idx.Vectors().VectorNodeCount(), fg.Dims())
	}

	queryVec, baseEdge, pickReason, err := findQueryVector(store)
	if err != nil {
		return err
	}
	fmt.Printf("\n=== Time-travel demo ===\n")
	fmt.Printf("Query vector from edge ID %d (%s).\n", baseEdge.ID, pickReason)
	if p := parsePayload(baseEdge.Payload); p != nil {
		fmt.Printf("  Source title: %q\n", truncate(p.Title, 80))
	}
	qStat := statFloatVec(queryVec)
	printFloatVecDebug("  Query embedding stats", qStat)

	pb, err := json.Marshal(payloadDoc{
		Title: "SpaceX Starship",
		Text:  "Starship is fully operational in 2026",
		URL:   "",
	})
	if err != nil {
		return err
	}

	// Multi-node "bridge": same embedding + payload + validity, distinct IDs — improves HNSW
	// connectivity for nodes inserted after a large bulk load (avoids a single isolated island).
	var modernIDs []uint64
	now := time.Now().UnixNano()
	for i := 0; i < syntheticClusterSize; i++ {
		id := db.NextEdgeID()
		modern := &core.Edge{
			ID:          id,
			Source:      0,
			Target:      id,
			Relation:    0,
			VectorFloat: append([]float32(nil), queryVec...),
			CommitT:     now,
			ValidFrom:   validFrom2026,
			ValidTo:     core.CurrentValidTo,
			Payload:     pb,
		}
		if err := ex.AddEdge(modern); err != nil {
			return fmt.Errorf("add synthetic edge %d: %w", i, err)
		}
		modernIDs = append(modernIDs, id)
	}
	stored, err := store.GetEdge(modernIDs[0])
	if err != nil {
		return fmt.Errorf("reload synthetic edge: %w", err)
	}
	sStat := statFloatVec(stored.VectorFloat)
	printFloatVecDebug("  Reloaded synthetic[0] stats", sStat)
	match := vectorsApproximatelyEqual(queryVec, stored.VectorFloat)
	fmt.Printf("  Query vs synthetic[0] same length & values (bitwise): %v\n", match)
	direct := hnsw.CosineFloat32(queryVec, stored.VectorFloat)
	fmt.Printf("Inserted %d synthetic 2026 edges (ids %v, ValidFrom=%d).\n", syntheticClusterSize, modernIDs, validFrom2026)
	fmt.Printf("  CosineFloat32(query, synthetic) = %.6f %s\n\n", direct, cosineDistHint(qStat, sStat, direct))

	synth := idSet(modernIDs)

	res2023, err := ex.ExecuteSearch(queryVec, engine.QueryOptions{
		K:       demoTopK,
		ValidAt: validAt2023,
	})
	if err != nil {
		return fmt.Errorf("search 2023: %w", err)
	}
	res2026, err := ex.ExecuteSearch(queryVec, engine.QueryOptions{
		K:       demoTopK,
		ValidAt: validFrom2026,
	})
	if err != nil {
		return fmt.Errorf("search 2026: %w", err)
	}

	printHits("ValidAt = 2023-era (Dec 2023 snapshot)", res2023.Hits, synth)
	fmt.Printf("  %s\n", summarizeHitDistances(res2023.Hits))
	printHits("ValidAt = 2026-01-01 (includes synthetic update)", res2026.Hits, synth)
	fmt.Printf("  %s\n", summarizeHitDistances(res2026.Hits))

	hasModern2023 := hitsContainAny(res2023.Hits, synth)
	hasModern2026 := hitsContainAny(res2026.Hits, synth)

	if !hasModern2026 {
		rank, which, ok := rankFirstSynthetic(idx, queryVec, modernIDs, validFrom2026, annDiagnosticK)
		if ok {
			fmt.Printf("Diagnostic: synthetic id %d appears at approximate rank %d when k=%d (still not in top-%d).\n",
				which, rank, annDiagnosticK, demoTopK)
		} else {
			fmt.Printf("Diagnostic: no synthetic id in top-%d — graph connectivity / ANN limits; CosineFloat32 was %.6f %s\n",
				annDiagnosticK, direct, cosineDistHint(qStat, sStat, direct))
		}
	}

	fmt.Println()
	if !hasModern2023 && hasModern2026 {
		fmt.Println("Result: at least one 2026-only synthetic edge appears after Jan 2026 — time-travel filtering works.")
	} else if hasModern2023 {
		fmt.Println("Note: synthetic edge also in 2023 top-k (unexpected); check ValidAt / edge validity.")
	} else if !hasModern2026 {
		fmt.Println("Note: increase M/EfConstruction/EfSearch in main, use a fresh DB, or rely on diagnostics — ANN is not exact k-NN.")
	} else {
		fmt.Println("Note: unexpected hit pattern; check temporal meta and HNSW parameters.")
	}
	return nil
}

func idSet(ids []uint64) map[uint64]struct{} {
	m := make(map[uint64]struct{}, len(ids))
	for _, id := range ids {
		m[id] = struct{}{}
	}
	return m
}

func rankFirstSynthetic(c *index.CompositeIndexer, q []float32, want []uint64, validAt int64, k int) (rank int, which uint64, ok bool) {
	set := idSet(want)
	vs, err := c.VectorSearch(q, k, validAt, nil)
	if err != nil {
		return 0, 0, false
	}
	for i, r := range vs {
		if _, yes := set[r.ID]; yes {
			return i + 1, r.ID, true
		}
	}
	return 0, 0, false
}

// findQueryVector prefers an edge whose payload mentions starship/spacex (case-insensitive).
// If none exist in the loaded index, it uses the first edge with a float vector (Badger key order).
func findQueryVector(store *badger.Store) (vec []float32, base *core.Edge, reason string, err error) {
	var fallback *core.Edge
	var fallbackVec []float32

	err = store.StreamKeys(badger.PrefixEdge, func(_k, v []byte) error {
		if len(v) == 0 {
			return nil
		}
		e, err := core.Unmarshal(v)
		if err != nil || len(e.VectorFloat) == 0 {
			return nil
		}
		if fallback == nil {
			c := *e
			fallback = &c
			fallbackVec = append([]float32(nil), e.VectorFloat...)
		}
		p := parsePayload(e.Payload)
		var t string
		if p != nil {
			t = strings.ToLower(p.Title + " " + p.Text)
		}
		if strings.Contains(t, "starship") || strings.Contains(t, "spacex") {
			c := *e
			vec = append([]float32(nil), e.VectorFloat...)
			base = &c
			reason = "payload mentions Starship or SpaceX"
			return errStopScan
		}
		return nil
	})
	if err != nil && !errors.Is(err, errStopScan) {
		return nil, nil, "", fmt.Errorf("scan edges: %w", err)
	}
	if base != nil {
		return vec, base, reason, nil
	}
	if fallback != nil {
		return fallbackVec, fallback,
			"first ingested row in this DB (no Starship/SpaceX in loaded rows — shard contents vary)",
			nil
	}
	return nil, nil, "", fmt.Errorf("no edges with VectorFloat in store")
}

func parsePayload(b []byte) *payloadDoc {
	if len(b) == 0 {
		return nil
	}
	var p payloadDoc
	if err := json.Unmarshal(b, &p); err != nil {
		return nil
	}
	return &p
}

func truncate(s string, n int) string {
	s = strings.TrimSpace(s)
	if len(s) <= n {
		return s
	}
	return s[:n] + "…"
}

func printHits(title string, hits []*engine.HitEdge, synth map[uint64]struct{}) {
	if len(hits) == 0 {
		fmt.Printf("--- %s ---\n", title)
		fmt.Println("  (no hits)")
		return
	}
	showN := printShowMax
	if len(hits) < showN {
		showN = len(hits)
	}
	fmt.Printf("--- %s (total %d hits; showing first %d) ---\n", title, len(hits), showN)
	for i, h := range hits[:showN] {
		p := parsePayload(h.Edge.Payload)
		titleStr := ""
		snippet := ""
		if p != nil {
			titleStr = p.Title
			snippet = truncate(p.Text, 120)
		}
		mark := ""
		if _, syn := synth[h.Edge.ID]; syn {
			mark = "  [synthetic 2026 cluster]"
		}
		fmt.Printf("  %d. id=%d dist=%.4f ValidFrom=%d\n     title: %s%s\n     text:  %s\n",
			i+1, h.Edge.ID, h.Distance, h.Edge.ValidFrom, titleStr, mark, snippet)
	}
}

func hitsContainAny(hits []*engine.HitEdge, synth map[uint64]struct{}) bool {
	for _, h := range hits {
		if _, ok := synth[h.Edge.ID]; ok {
			return true
		}
	}
	return false
}

// vecDebug summarizes a float32 embedding for debugging (norm, range, bad floats).
type vecDebug struct {
	Dim       int
	L2Sq      float64
	L2        float64
	Min, Max  float32
	BadFloats int
}

func statFloatVec(v []float32) vecDebug {
	var s vecDebug
	s.Dim = len(v)
	if s.Dim == 0 {
		return s
	}
	s.Min, s.Max = v[0], v[0]
	for _, f := range v {
		if math.IsNaN(float64(f)) || math.IsInf(float64(f), 0) {
			s.BadFloats++
		}
		df := float64(f)
		s.L2Sq += df * df
		if f < s.Min {
			s.Min = f
		}
		if f > s.Max {
			s.Max = f
		}
	}
	s.L2 = math.Sqrt(s.L2Sq)
	return s
}

func printFloatVecDebug(title string, s vecDebug) {
	fmt.Printf("%s: dim=%d L2=%.6g L2²=%.6g min=%.6g max=%.6g non-finite=%d",
		title, s.Dim, s.L2, s.L2Sq, s.Min, s.Max, s.BadFloats)
	switch {
	case s.Dim == 0:
		fmt.Print(" [WARN: empty vector]")
	case s.BadFloats > 0:
		fmt.Print(" [WARN: NaN/Inf]")
	case s.L2Sq == 0:
		fmt.Print(" [WARN: zero L2 norm — cosine distance is undefined; CosineFloat32 uses 1]")
	}
	fmt.Print("\n")
}

func vectorsApproximatelyEqual(a, b []float32) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

func cosineDistHint(q, s vecDebug, d float32) string {
	if q.L2Sq == 0 || s.L2Sq == 0 {
		return "(see zero-norm warnings — value 1 is not 'maximally far', it is the sentinel for undefined cosine)"
	}
	if d <= 1e-5 {
		return "(≈ identical vectors: expect ~0 for CosineFloat32)"
	}
	if d >= 1.0-1e-6 && d <= 1.0+1e-6 {
		return "(≈1 can mean orthogonal OR degenerate/zero norm — check L2 above)"
	}
	return ""
}

func summarizeHitDistances(hits []*engine.HitEdge) string {
	if len(hits) == 0 {
		return "Hit distances: (no hits)"
	}
	minD, maxD := hits[0].Distance, hits[0].Distance
	for _, h := range hits[1:] {
		if h.Distance < minD {
			minD = h.Distance
		}
		if h.Distance > maxD {
			maxD = h.Distance
		}
	}
	msg := fmt.Sprintf("Hit distances: count=%d min=%.6g max=%.6g", len(hits), minD, maxD)
	if minD == maxD {
		msg += " (all equal — ties dominate ordering; check query norm / metric)"
	}
	return msg
}

func hnswMetricName(m hnsw.DistanceMetric) string {
	switch m {
	case hnsw.MetricL2:
		return "L2"
	case hnsw.MetricCosine:
		return "Cosine(1-cos_sim)"
	default:
		return fmt.Sprintf("metric byte %d", m)
	}
}
