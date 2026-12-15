package engine

import (
	"fmt"

	"github.com/chronodb-oss/chronodb/internal/core"
	"github.com/chronodb-oss/chronodb/internal/index"
	"github.com/chronodb-oss/chronodb/internal/index/graph"
	"github.com/chronodb-oss/chronodb/internal/index/vector"
	"github.com/chronodb-oss/chronodb/internal/storage/badger"
)

// MaxGraphExpandDepth is the upper bound for QueryOptions.GraphDepth when ExpandGraph is set.
const MaxGraphExpandDepth = 3

// MaxSearchK caps k-NN result size (mirrors server.MaxSearchK).
const MaxSearchK = 10_000

// QueryOptions configures fused vector (+ optional attribute + temporal + graph) retrieval.
type QueryOptions struct {
	K           int
	ValidAt     int64 // vector.NoTemporalFilter (-1) skips temporal checks
	Attributes  map[uint32]string
	ExpandGraph bool
	GraphDepth  int // when ExpandGraph: clamped to [1, MaxGraphExpandDepth]; 0 means 1
}

// QueryResult contains materialized vector hits and optional graph-expanded edges.
type QueryResult struct {
	Hits     []*HitEdge
	Expanded []*core.Edge
}

// HitEdge is a vector neighbor with its full stored edge row.
type HitEdge struct {
	Edge     *core.Edge
	Distance float32
}

// Executor runs the fused retrieval pipeline over a CompositeIndexer.
type Executor struct {
	idx *index.CompositeIndexer
}

// NewExecutor constructs an executor bound to idx.
func NewExecutor(idx *index.CompositeIndexer) *Executor {
	return &Executor{idx: idx}
}

// AddEdge persists and indexes an edge (bitmap + graph + vector).
func (e *Executor) AddEdge(edge *core.Edge) error {
	return e.idx.AddEdge(edge)
}

// IngestBatch persists edges with batched Badger writes, then indexes bitmaps and vectors.
func (e *Executor) IngestBatch(edges []*core.Edge) error {
	return e.idx.IngestBatch(edges)
}

// DeleteEdge removes one edge from storage and all indexes.
func (e *Executor) DeleteEdge(id uint64) (bool, error) {
	return e.idx.DeleteEdge(id)
}

// ExecuteSearch runs vector search (with optional attribute bitmap + temporal filters),
// materializes hits, and optionally expands each hit via temporal BFS from Source/Target.
func (e *Executor) ExecuteSearch(queryVec []float32, opts QueryOptions) (*QueryResult, error) {
	k := opts.K
	if k <= 0 {
		k = 10
	}
	if k > MaxSearchK {
		return nil, fmt.Errorf("k %d exceeds max supported %d", k, MaxSearchK)
	}
	validAt := opts.ValidAt

	vs, err := e.idx.VectorSearch(queryVec, k, validAt, opts.Attributes)
	if err != nil {
		return nil, err
	}

	store := e.idx.Store()
	hits := make([]*HitEdge, 0, len(vs))
	for _, r := range vs {
		ed, err := store.GetEdge(r.ID)
		if err != nil {
			// Stale vector index: edge removed from Badger but ID still in HNSW — skip hit.
			if err == badger.ErrEdgeNotFound {
				continue
			}
			return nil, err
		}
		hits = append(hits, &HitEdge{Edge: ed, Distance: r.Distance})
	}

	out := &QueryResult{Hits: hits}
	if !opts.ExpandGraph || len(hits) == 0 {
		return out, nil
	}

	depth := opts.GraphDepth
	if depth < 1 {
		depth = 1
	}
	if depth > MaxGraphExpandDepth {
		depth = MaxGraphExpandDepth
	}
	bfsValid := validAt
	if bfsValid == vector.NoTemporalFilter {
		bfsValid = graph.NoTemporalFilter
	}

	ge := e.idx.Graph()
	seen := make(map[uint64]struct{})
	var expanded []*core.Edge

	for _, h := range hits {
		if h.Edge == nil {
			continue
		}
		for _, start := range []uint64{h.Edge.Source, h.Edge.Target} {
			edges, err := ge.BFS(start, depth, bfsValid)
			if err != nil {
				return nil, fmt.Errorf("graph bfs from %d: %w", start, err)
			}
			for _, ee := range edges {
				if _, ok := seen[ee.ID]; ok {
					continue
				}
				seen[ee.ID] = struct{}{}
				expanded = append(expanded, ee)
			}
		}
	}
	out.Expanded = expanded
	return out, nil
}
