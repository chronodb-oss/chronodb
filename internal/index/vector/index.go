package vector

import (
	"fmt"
	"math"
	"sync"

	"github.com/RoaringBitmap/roaring"
	"github.com/chronodb-oss/chronodb/internal/core"
	"github.com/chronodb-oss/chronodb/internal/index/vector/hnsw"
)

// NoTemporalFilter skips ValidFrom/ValidTo checks (same convention as graph package).
const NoTemporalFilter int64 = -1

// SearchResult is one vector hit from Search.
type SearchResult struct {
	ID       uint64
	Distance float32
}

// VectorIndex is the fused semantic index over edge embeddings.
type VectorIndex interface {
	Add(e *core.Edge) error
	Search(q []float32, k int, validAt int64, filter *roaring.Bitmap) ([]SearchResult, error)
}

// TemporalVectorIndex is an in-memory HNSW: either SQ8 ([]int8) or raw float32 vectors, with a temporal side-table.
type TemporalVectorIndex struct {
	cfg    IndexConfig
	graph  *hnsw.Graph
	floatG *hnsw.FloatGraph
	mu     sync.RWMutex
	meta   map[uint64]edgeMeta
	// maxCommitT is the max CommitT seen among indexed edges (for snapshot delta catch-up).
	maxCommitT int64
}

const maxIndexedEdgeID = uint64(math.MaxUint32)

func applySQ8GraphConfig(g *hnsw.Graph, cfg IndexConfig) {
	g.M = cfg.M
	g.Ml = 0.25
	g.EfConstruction = cfg.EfConstruction
	g.EfSearch = cfg.EfSearch
	switch cfg.Metric {
	case L2:
		g.Distance = hnsw.EuclideanDistance
		g.Metric = hnsw.MetricL2
	default:
		g.Distance = hnsw.CosineDistance
		g.Metric = hnsw.MetricCosine
	}
}

func applyFloatGraphConfig(g *hnsw.FloatGraph, cfg IndexConfig) {
	g.M = cfg.M
	g.Ml = 0.25
	g.EfConstruction = cfg.EfConstruction
	g.EfSearch = cfg.EfSearch
	switch cfg.Metric {
	case L2:
		g.Distance = hnsw.EuclideanFloat32
		g.Metric = hnsw.MetricL2
	default:
		g.Distance = hnsw.CosineFloat32
		g.Metric = hnsw.MetricCosine
	}
}

type edgeMeta struct {
	ValidFrom int64
	ValidTo   int64
}

// NewTemporalVectorIndex builds an empty index with default HNSW parameters (SQ8 / cosine).
func NewTemporalVectorIndex() *TemporalVectorIndex {
	return NewTemporalVectorIndexFromConfig(DefaultConfig())
}

// NewTemporalVectorIndexFromConfig builds an index from declarative config (SQ8 or float32 HNSW).
func NewTemporalVectorIndexFromConfig(cfg IndexConfig) *TemporalVectorIndex {
	t := &TemporalVectorIndex{
		cfg:  cfg,
		meta: make(map[uint64]edgeMeta),
	}
	switch cfg.Type {
	case HNSW_FLAT:
		fg := hnsw.NewFloatGraph()
		applyFloatGraphConfig(fg, cfg)
		t.floatG = fg
	default:
		g := hnsw.NewGraph()
		applySQ8GraphConfig(g, cfg)
		t.graph = g
	}
	return t
}

// Graph returns the SQ8 HNSW graph, or nil when the index uses raw float32 (FloatGraph).
func (t *TemporalVectorIndex) Graph() *hnsw.Graph { return t.graph }

// FloatGraph returns the raw float32 HNSW graph, or nil when the index uses SQ8 only.
func (t *TemporalVectorIndex) FloatGraph() *hnsw.FloatGraph { return t.floatG }

// EnableFloat32Mode switches an empty index to raw float32 HNSW. Call before the first Add
// with VectorFloat; mutually exclusive with non-empty SQ8 data.
func (t *TemporalVectorIndex) EnableFloat32Mode() error {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.cfg.Type == HNSW_FLAT && t.floatG != nil {
		return nil
	}
	if t.graph != nil && t.graph.Len() > 0 {
		return fmt.Errorf("vector: EnableFloat32Mode: SQ8 index already has vectors")
	}
	t.cfg.Type = HNSW_FLAT
	t.graph = nil
	fg := hnsw.NewFloatGraph()
	applyFloatGraphConfig(fg, t.cfg)
	t.floatG = fg
	return nil
}

// VectorNodeCount returns the number of vectors in the active graph (SQ8 or float).
func (t *TemporalVectorIndex) VectorNodeCount() int {
	t.mu.RLock()
	defer t.mu.RUnlock()
	if t.floatG != nil {
		return t.floatG.Len()
	}
	if t.graph != nil {
		return t.graph.Len()
	}
	return 0
}

// Has reports whether id is present in the temporal vector index.
func (t *TemporalVectorIndex) Has(id uint64) bool {
	t.mu.RLock()
	defer t.mu.RUnlock()
	_, ok := t.meta[id]
	return ok
}

// IndexedIDs returns a snapshot of all edge IDs currently in the vector index.
func (t *TemporalVectorIndex) IndexedIDs() []uint64 {
	t.mu.RLock()
	defer t.mu.RUnlock()
	out := make([]uint64, 0, len(t.meta))
	for id := range t.meta {
		out = append(out, id)
	}
	return out
}

// insertSQ8Locked adds a quantized vector to the SQ8 graph. t.mu must be held.
func (t *TemporalVectorIndex) insertSQ8Locked(id uint64, vec []int8, validFrom, validTo, commitT int64) error {
	if id > maxIndexedEdgeID {
		return fmt.Errorf("vector: edge id %d exceeds max supported id %d", id, maxIndexedEdgeID)
	}
	if t.floatG != nil && t.floatG.Len() > 0 {
		return fmt.Errorf("vector: cannot add SQ8 vector to non-empty float32 index")
	}
	if t.graph == nil {
		t.graph = hnsw.NewGraph()
		applySQ8GraphConfig(t.graph, t.cfg)
	}
	if d := t.graph.Dims(); d > 0 && d != len(vec) {
		return fmt.Errorf("vector: dimension mismatch index=%d edge=%d", d, len(vec))
	}
	if _, exists := t.meta[id]; exists {
		t.graph.Delete(id)
	}
	t.graph.Add(hnsw.MakeNode(id, vec))
	t.meta[id] = edgeMeta{ValidFrom: validFrom, ValidTo: validTo}
	if commitT > t.maxCommitT {
		t.maxCommitT = commitT
	}
	return nil
}

// addLocked inserts one edge vector. t.mu must be held.
func (t *TemporalVectorIndex) addLocked(e *core.Edge) error {
	if e.ID > maxIndexedEdgeID {
		return fmt.Errorf("vector: edge id %d exceeds max supported id %d", e.ID, maxIndexedEdgeID)
	}
	if len(e.Vector) > 0 && len(e.VectorFloat) > 0 {
		return fmt.Errorf("vector: edge cannot have both Vector and VectorFloat")
	}
	if len(e.Vector) == 0 && len(e.VectorFloat) == 0 {
		return nil
	}

	if len(e.VectorFloat) > 0 {
		if t.cfg.Type == HNSW_FLAT {
			vec := make([]float32, len(e.VectorFloat))
			copy(vec, e.VectorFloat)
			if t.graph != nil && t.graph.Len() > 0 {
				return fmt.Errorf("vector: cannot add float32 vector to non-empty SQ8 index")
			}
			if t.floatG == nil {
				return fmt.Errorf("vector: float graph not initialized")
			}
			if d := t.floatG.Dims(); d > 0 && d != len(vec) {
				return fmt.Errorf("vector: dimension mismatch index=%d edge=%d", d, len(vec))
			}
			if _, exists := t.meta[e.ID]; exists {
				t.floatG.Delete(e.ID)
			}
			t.floatG.Add(hnsw.MakeFloatNode(e.ID, vec))
			t.meta[e.ID] = edgeMeta{ValidFrom: e.ValidFrom, ValidTo: e.ValidTo}
			if e.CommitT > t.maxCommitT {
				t.maxCommitT = e.CommitT
			}
			return nil
		}
		q8 := QuantizeSQ8(e.VectorFloat)
		vec := make([]int8, len(q8))
		copy(vec, q8)
		return t.insertSQ8Locked(e.ID, vec, e.ValidFrom, e.ValidTo, e.CommitT)
	}

	if t.cfg.Type != HNSW_SQ8 {
		return fmt.Errorf("vector: index is configured for raw float32; cannot add SQ8 Vector")
	}

	vec := make([]int8, len(e.Vector))
	copy(vec, e.Vector)
	return t.insertSQ8Locked(e.ID, vec, e.ValidFrom, e.ValidTo, e.CommitT)
}

// UpdateTemporalMeta updates validity bounds for an already-indexed edge without
// deleting/re-inserting the HNSW node (avoids graph churn on CloseEdge).
func (t *TemporalVectorIndex) UpdateTemporalMeta(id uint64, validFrom, validTo, commitT int64) error {
	t.mu.Lock()
	defer t.mu.Unlock()
	meta, ok := t.meta[id]
	if !ok {
		return fmt.Errorf("vector: edge id %d not in index", id)
	}
	meta.ValidFrom = validFrom
	meta.ValidTo = validTo
	t.meta[id] = meta
	if commitT > t.maxCommitT {
		t.maxCommitT = commitT
	}
	return nil
}

// Add inserts an edge vector into the index (no-op if both Vector and VectorFloat are empty).
func (t *TemporalVectorIndex) Add(e *core.Edge) error {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.addLocked(e)
}

// AddBatch indexes many edges while holding the index mutex once (faster than repeated Add for large batches).
func (t *TemporalVectorIndex) AddBatch(edges []*core.Edge) error {
	for _, e := range edges {
		// Per-edge lock so searches can interleave during large ingests.
		if err := t.Add(e); err != nil {
			return err
		}
	}
	return nil
}

// MaxCommitT returns the largest CommitT among edges indexed in this vector layer.
func (t *TemporalVectorIndex) MaxCommitT() int64 {
	t.mu.RLock()
	defer t.mu.RUnlock()
	return t.maxCommitT
}

// Remove deletes an edge ID from the index.
func (t *TemporalVectorIndex) Remove(id uint64) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.floatG != nil && t.floatG.Delete(id) {
		delete(t.meta, id)
		return
	}
	if t.graph != nil && t.graph.Delete(id) {
		delete(t.meta, id)
	}
}

// Search runs k-NN with optional temporal validity and Roaring membership filter.
func (t *TemporalVectorIndex) Search(q []float32, k int, validAt int64, filter *roaring.Bitmap) ([]SearchResult, error) {
	if k <= 0 {
		return nil, nil
	}

	t.mu.RLock()
	defer t.mu.RUnlock()

	useFloat := t.floatG != nil && t.floatG.Len() > 0
	useInt8 := t.graph != nil && t.graph.Len() > 0
	if !useFloat && !useInt8 {
		return nil, nil
	}

	filterFn := func(id uint64) bool {
		if validAt != NoTemporalFilter {
			m, ok := t.meta[id]
			if !ok {
				return false
			}
			if !core.ValidAt(m.ValidFrom, m.ValidTo, validAt) {
				return false
			}
		}
		if filter != nil {
			if id > 0xFFFFFFFF {
				return false
			}
			if !filter.Contains(uint32(id)) {
				return false
			}
		}
		return true
	}

	if useFloat {
		if d := t.floatG.Dims(); d > 0 && len(q) != d {
			return nil, fmt.Errorf("vector: query dim %d != index dim %d", len(q), d)
		}
		raw := t.floatG.SearchFiltered(q, k, filterFn)
		if len(raw) < k {
			raw = t.exactFloatLocked(q, k, filterFn, raw)
		}
		out := make([]SearchResult, len(raw))
		for i, r := range raw {
			out[i] = SearchResult{ID: r.Key, Distance: r.Distance}
		}
		return out, nil
	}

	q8 := QuantizeSQ8(q)
	if d := t.graph.Dims(); d > 0 && len(q) != d {
		return nil, fmt.Errorf("vector: query dim %d != index dim %d", len(q), d)
	}
	raw := t.graph.SearchFiltered(q8, k, filterFn)
	if len(raw) < k {
		raw = t.exactSQ8Locked(q8, k, filterFn, raw)
	}
	out := make([]SearchResult, len(raw))
	for i, r := range raw {
		out[i] = SearchResult{ID: r.Key, Distance: r.Distance}
	}
	return out, nil
}

// SearchWithRange is like Search but quantizes the query with QuantizeSQ8Range(q, qmin, qmax).
// Use when indexed vectors were stored with QuantizeSQ8Range using the same bounds (e.g. SIFT).
// For raw float32 indexes, qmin/qmax are ignored and the query is used as-is.
func (t *TemporalVectorIndex) SearchWithRange(q []float32, k int, validAt int64, filter *roaring.Bitmap, qmin, qmax float32) ([]SearchResult, error) {
	if k <= 0 {
		return nil, nil
	}

	t.mu.RLock()
	defer t.mu.RUnlock()

	if t.floatG != nil && t.floatG.Len() > 0 {
		return t.searchFloatLocked(q, k, validAt, filter)
	}
	if t.graph == nil || t.graph.Len() == 0 {
		return nil, nil
	}

	q8 := QuantizeSQ8Range(q, qmin, qmax)
	if d := t.graph.Dims(); d > 0 && len(q) != d {
		return nil, fmt.Errorf("vector: query dim %d != index dim %d", len(q), d)
	}

	filterFn := func(id uint64) bool {
		if validAt != NoTemporalFilter {
			m, ok := t.meta[id]
			if !ok {
				return false
			}
			if !core.ValidAt(m.ValidFrom, m.ValidTo, validAt) {
				return false
			}
		}
		if filter != nil {
			if id > 0xFFFFFFFF {
				return false
			}
			if !filter.Contains(uint32(id)) {
				return false
			}
		}
		return true
	}

	raw := t.graph.SearchFiltered(q8, k, filterFn)
	if len(raw) < k {
		raw = t.exactSQ8Locked(q8, k, filterFn, raw)
	}
	out := make([]SearchResult, len(raw))
	for i, r := range raw {
		out[i] = SearchResult{ID: r.Key, Distance: r.Distance}
	}
	return out, nil
}

func (t *TemporalVectorIndex) exactSQ8Locked(q8 []int8, k int, filterFn func(uint64) bool, seed []hnsw.SearchResult) []hnsw.SearchResult {
	type sc struct {
		id uint64
		d  float32
	}
	seen := make(map[uint64]struct{}, len(seed)+k)
	best := make([]sc, 0, k)
	distFn := t.graph.Distance
	if distFn == nil {
		distFn = hnsw.CosineDistance
	}
	insert := func(id uint64, d float32) {
		if _, ok := seen[id]; ok {
			return
		}
		seen[id] = struct{}{}
		if len(best) < k {
			best = append(best, sc{id, d})
			for i := len(best) - 1; i > 0 && best[i].d < best[i-1].d; i-- {
				best[i], best[i-1] = best[i-1], best[i]
			}
			return
		}
		if d >= best[k-1].d {
			return
		}
		best[k-1] = sc{id, d}
		for i := k - 1; i > 0 && best[i].d < best[i-1].d; i-- {
			best[i], best[i-1] = best[i-1], best[i]
		}
	}
	for _, r := range seed {
		insert(r.Key, r.Distance)
	}
	for id := range t.meta {
		if !filterFn(id) {
			continue
		}
		vec, ok := t.graph.Lookup(id)
		if !ok {
			continue
		}
		insert(id, distFn(q8, vec))
	}
	out := make([]hnsw.SearchResult, len(best))
	for i, b := range best {
		out[i] = hnsw.SearchResult{Node: hnsw.Node{Key: b.id}, Distance: b.d}
	}
	return out
}

func (t *TemporalVectorIndex) exactFloatLocked(q []float32, k int, filterFn func(uint64) bool, seed []hnsw.FloatSearchResult) []hnsw.FloatSearchResult {
	type sc struct {
		id uint64
		d  float32
	}
	seen := make(map[uint64]struct{}, len(seed)+k)
	best := make([]sc, 0, k)
	distFn := t.floatG.Distance
	if distFn == nil {
		distFn = hnsw.CosineFloat32
	}
	insert := func(id uint64, d float32) {
		if _, ok := seen[id]; ok {
			return
		}
		seen[id] = struct{}{}
		if len(best) < k {
			best = append(best, sc{id, d})
			for i := len(best) - 1; i > 0 && best[i].d < best[i-1].d; i-- {
				best[i], best[i-1] = best[i-1], best[i]
			}
			return
		}
		if d >= best[k-1].d {
			return
		}
		best[k-1] = sc{id, d}
		for i := k - 1; i > 0 && best[i].d < best[i-1].d; i-- {
			best[i], best[i-1] = best[i-1], best[i]
		}
	}
	for _, r := range seed {
		insert(r.Key, r.Distance)
	}
	for id := range t.meta {
		if !filterFn(id) {
			continue
		}
		vec, ok := t.floatG.Lookup(id)
		if !ok {
			continue
		}
		insert(id, distFn(q, vec))
	}
	out := make([]hnsw.FloatSearchResult, len(best))
	for i, b := range best {
		out[i] = hnsw.FloatSearchResult{FloatNode: hnsw.FloatNode{Key: b.id}, Distance: b.d}
	}
	return out
}

func (t *TemporalVectorIndex) searchFloatLocked(q []float32, k int, validAt int64, filter *roaring.Bitmap) ([]SearchResult, error) {
	if d := t.floatG.Dims(); d > 0 && len(q) != d {
		return nil, fmt.Errorf("vector: query dim %d != index dim %d", len(q), d)
	}
	filterFn := func(id uint64) bool {
		if validAt != NoTemporalFilter {
			m, ok := t.meta[id]
			if !ok {
				return false
			}
			if !core.ValidAt(m.ValidFrom, m.ValidTo, validAt) {
				return false
			}
		}
		if filter != nil {
			if id > 0xFFFFFFFF {
				return false
			}
			if !filter.Contains(uint32(id)) {
				return false
			}
		}
		return true
	}
	raw := t.floatG.SearchFiltered(q, k, filterFn)
	if len(raw) < k {
		raw = t.exactFloatLocked(q, k, filterFn, raw)
	}
	out := make([]SearchResult, len(raw))
	for i, r := range raw {
		out[i] = SearchResult{ID: r.Key, Distance: r.Distance}
	}
	return out, nil
}

// ExpectedDims returns the current index dimensions (0 means unset).
func (t *TemporalVectorIndex) ExpectedDims() int {
	t.mu.RLock()
	defer t.mu.RUnlock()
	if t.floatG != nil {
		return t.floatG.Dims()
	}
	if t.graph != nil {
		return t.graph.Dims()
	}
	return 0
}

// ValidateBatch checks IDs and vector dimensionality before persistence/indexing.
func (t *TemporalVectorIndex) ValidateBatch(edges []*core.Edge) error {
	t.mu.RLock()
	defer t.mu.RUnlock()

	expected := 0
	if t.floatG != nil {
		expected = t.floatG.Dims()
	} else if t.graph != nil {
		expected = t.graph.Dims()
	}

	for _, e := range edges {
		if e.ID > maxIndexedEdgeID {
			return fmt.Errorf("vector: edge id %d exceeds max supported id %d", e.ID, maxIndexedEdgeID)
		}
		dims := 0
		if len(e.VectorFloat) > 0 {
			dims = len(e.VectorFloat)
		} else if len(e.Vector) > 0 {
			dims = len(e.Vector)
		}
		if dims == 0 {
			continue
		}
		if expected == 0 {
			expected = dims
			continue
		}
		if dims != expected {
			return fmt.Errorf("vector: dimension mismatch index=%d edge=%d", expected, dims)
		}
	}
	return nil
}
