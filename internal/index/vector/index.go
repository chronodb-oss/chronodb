package vector

import (
	"fmt"
	"math"
	"slices"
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

// TemporalVectorIndex is an in-memory vector index over the current version of every edge, with
// enough history beside it to answer searches as of an earlier commit time (see history.go).
type TemporalVectorIndex struct {
	cfg IndexConfig
	mu  sync.RWMutex
	// Exactly one of these is set, depending on cfg.Type.
	graph  *hnsw.Graph
	floatG *hnsw.FloatGraph
	meta   []edgeMeta // of the current version, by graph slot

	past     map[uint64][]pastVersion
	detached map[uint64]struct{} // edges with a past version that has its own vector
}

const maxIndexedEdgeID = uint64(math.MaxUint32)

type edgeMeta struct {
	commitT, validFrom, validTo int64
	firstCommitT                int64 // of the oldest version, so as-of searches can skip later edges
}

// embedding is a vector in the form the index stores: one of the two is set.
type embedding struct {
	q8  []int8
	f32 []float32
}

func (v embedding) dims() int { return len(v.q8) + len(v.f32) }

func (v embedding) equal(o embedding) bool {
	return slices.Equal(v.q8, o.q8) && slices.Equal(v.f32, o.f32)
}

func (v embedding) clone() embedding {
	return embedding{slices.Clone(v.q8), slices.Clone(v.f32)}
}

// NewTemporalVectorIndex builds an empty index with default parameters (SQ8, cosine).
func NewTemporalVectorIndex() *TemporalVectorIndex {
	return NewTemporalVectorIndexFromConfig(DefaultConfig())
}

// NewTemporalVectorIndexFromConfig builds an empty index from declarative config.
func NewTemporalVectorIndexFromConfig(cfg IndexConfig) *TemporalVectorIndex {
	t := &TemporalVectorIndex{
		cfg:      cfg,
		past:     make(map[uint64][]pastVersion),
		detached: make(map[uint64]struct{}),
	}
	metric := hnsw.MetricCosine
	if cfg.Metric == L2 {
		metric = hnsw.MetricL2
	}
	if cfg.Type == HNSW_FLAT {
		t.floatG = hnsw.New[float32](metric)
		t.floatG.M = cfg.M
		setParams(t.floatG, cfg)
	} else {
		t.graph = hnsw.New[int8](metric)
		t.graph.M = cfg.M
		setParams(t.graph, cfg)
	}
	return t
}

func setParams[T hnsw.Elem](g *hnsw.Index[T], cfg IndexConfig) {
	g.EfConstruction, g.EfSearch, g.NoGroups = cfg.EfConstruction, cfg.EfSearch, cfg.NoGroups
}

// Graph returns the SQ8 graph, or nil when the index holds float32 vectors.
func (t *TemporalVectorIndex) Graph() *hnsw.Graph { return t.graph }

// FloatGraph returns the float32 graph, or nil when the index holds SQ8 vectors.
func (t *TemporalVectorIndex) FloatGraph() *hnsw.FloatGraph { return t.floatG }

// SetVector stores a copy of vec on e in the form this index holds.
func (t *TemporalVectorIndex) SetVector(e *core.Edge, vec []float32) {
	if t.floatG != nil {
		e.Vector, e.VectorFloat = nil, append([]float32(nil), vec...)
	} else {
		e.Vector, e.VectorFloat = QuantizeSQ8(vec), nil
	}
}

// VectorNodeCount returns the number of edges with a current vector.
func (t *TemporalVectorIndex) VectorNodeCount() int {
	t.mu.RLock()
	defer t.mu.RUnlock()
	return t.lenLocked()
}

func (t *TemporalVectorIndex) lenLocked() int {
	if t.floatG != nil {
		return t.floatG.Len()
	}
	return t.graph.Len()
}

func (t *TemporalVectorIndex) slotLocked(id uint64) (uint32, bool) {
	if t.floatG != nil {
		return t.floatG.Slot(id)
	}
	return t.graph.Slot(id)
}

// currentLocked returns the indexed vector of id, which is only valid until the next write.
func (t *TemporalVectorIndex) currentLocked(id uint64) (v embedding, ok bool) {
	if t.floatG != nil {
		v.f32, ok = t.floatG.Lookup(id)
	} else {
		v.q8, ok = t.graph.Lookup(id)
	}
	return v, ok
}

func (t *TemporalVectorIndex) setMetaLocked(e *core.Edge) {
	s, ok := t.slotLocked(e.ID)
	if !ok {
		return
	}
	if n := int(s) + 1; n > len(t.meta) {
		t.meta = append(t.meta, make([]edgeMeta, n-len(t.meta))...)
	}
	t.meta[s] = edgeMeta{e.CommitT, e.ValidFrom, e.ValidTo, e.CommitT}
	if past := t.past[e.ID]; len(past) > 0 {
		t.meta[s].firstCommitT = min(past[0].commitT, e.CommitT)
	}
}

func (t *TemporalVectorIndex) removeNodeLocked(id uint64) {
	if t.floatG != nil {
		t.floatG.Delete(id)
	} else {
		t.graph.Delete(id)
	}
}

// checkLocked reports why e cannot be indexed, given the index's dimension (0 if none yet).
func (t *TemporalVectorIndex) checkLocked(e *core.Edge, dims int) error {
	switch n := len(e.Vector) + len(e.VectorFloat); {
	case e.ID > maxIndexedEdgeID:
		return fmt.Errorf("vector: edge id %d exceeds max supported id %d", e.ID, maxIndexedEdgeID)
	case len(e.Vector) > 0 && len(e.VectorFloat) > 0:
		return fmt.Errorf("vector: edge %d has both Vector and VectorFloat", e.ID)
	case t.floatG != nil && len(e.Vector) > 0:
		return fmt.Errorf("vector: edge %d has an SQ8 vector but the index is float32", e.ID)
	case n > 0 && dims > 0 && n != dims:
		return fmt.Errorf("vector: dimension mismatch index=%d edge=%d", dims, n)
	}
	return nil
}

// Add makes e the current version of its edge without recording history (no-op if it has no
// vector). Writers that replace a stored version use Apply.
func (t *TemporalVectorIndex) Add(e *core.Edge) error { return t.Apply(e, nil) }

// Remove erases an edge and its history from the index.
func (t *TemporalVectorIndex) Remove(id uint64) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.removeNodeLocked(id)
	delete(t.past, id)
	delete(t.detached, id)
}

// Search runs k-NN over current versions with optional valid-time and membership filters.
func (t *TemporalVectorIndex) Search(q []float32, k int, validAt int64, filter *roaring.Bitmap) ([]SearchResult, error) {
	return t.SearchView(q, k, View{ValidAt: validAt, Members: filter})
}

// SearchWithRange is like Search but quantizes the query with QuantizeSQ8Range(q, qmin, qmax).
// Use when indexed vectors were stored with QuantizeSQ8Range using the same bounds (e.g. SIFT).
// For raw float32 indexes, qmin/qmax are ignored and the query is used as-is.
func (t *TemporalVectorIndex) SearchWithRange(q []float32, k int, validAt int64, filter *roaring.Bitmap, qmin, qmax float32) ([]SearchResult, error) {
	quantize := func(q []float32) []int8 { return QuantizeSQ8Range(q, qmin, qmax) }
	return t.search(q, quantize, k, View{ValidAt: validAt, Members: filter})
}

// ExpectedDims returns the current index dimensions (0 means unset).
func (t *TemporalVectorIndex) ExpectedDims() int {
	t.mu.RLock()
	defer t.mu.RUnlock()
	return t.dimsLocked()
}

func (t *TemporalVectorIndex) dimsLocked() int {
	if t.floatG != nil {
		return t.floatG.Dims()
	}
	return t.graph.Dims()
}

// ValidateBatch reports whether every edge can be indexed, so that callers can reject a batch
// before persisting any of it.
func (t *TemporalVectorIndex) ValidateBatch(edges []*core.Edge) error {
	t.mu.RLock()
	defer t.mu.RUnlock()
	dims := t.dimsLocked()
	for _, e := range edges {
		if err := t.checkLocked(e, dims); err != nil {
			return err
		}
		if dims == 0 {
			dims = len(e.Vector) + len(e.VectorFloat)
		}
	}
	return nil
}
