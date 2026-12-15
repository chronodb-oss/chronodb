package engine

import (
	"errors"
	"fmt"
	"slices"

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
	K       int
	ValidAt int64 // vector.NoTemporalFilter (-1) skips temporal checks
	// AsOf answers as the database knew things at this transaction time (Unix nanoseconds).
	// 0 means the latest state; future times fail with index.ErrFutureAsOf.
	AsOf        int64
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

// AddEdge persists and indexes an edge (bitmap + graph + vector), stamping its CommitT.
func (e *Executor) AddEdge(edge *core.Edge) error {
	return e.idx.AddEdge(edge)
}

// IngestBatch persists edges with batched Badger writes, then indexes bitmaps and vectors.
func (e *Executor) IngestBatch(edges []*core.Edge) error {
	return e.idx.IngestBatch(edges)
}

// DeleteEdge erases one edge and its history from storage and all indexes.
func (e *Executor) DeleteEdge(id uint64) (bool, error) {
	return e.idx.DeleteEdge(id)
}

// GetEdge returns an edge as of transaction time asOf (0 means the latest version).
func (e *Executor) GetEdge(id uint64, asOf int64) (*core.Edge, error) {
	if asOf == 0 {
		return e.idx.Store().GetEdge(id)
	}
	if err := e.idx.Settle(asOf); err != nil {
		return nil, err
	}
	return e.idx.Store().GetEdgeAsOf(id, asOf)
}

// StreamEdges calls fn with every edge as of transaction time asOf (0 means the latest state),
// in ID order.
func (e *Executor) StreamEdges(asOf int64, fn func(*core.Edge) error) error {
	if asOf == 0 {
		return e.idx.Store().StreamEdgesByPrefix(badger.PrefixEdge, 0, fn)
	}
	if err := e.idx.Settle(asOf); err != nil {
		return err
	}
	return e.idx.Store().StreamEdgesAsOf(asOf, fn)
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

	if opts.AsOf != 0 {
		if err := e.idx.Settle(opts.AsOf); err != nil {
			return nil, err
		}
	}

	vs, err := e.idx.VectorSearchAsOf(queryVec, k, validAt, opts.AsOf, opts.Attributes)
	if err != nil {
		return nil, err
	}
	tags, _ := e.idx.Bitmaps().TagIDs(opts.Attributes)

	hits := make([]*HitEdge, 0, len(vs))
	for _, r := range vs {
		ed, err := e.GetEdge(r.ID, opts.AsOf)
		if errors.Is(err, badger.ErrEdgeNotFound) {
			continue // deleted since the index was searched
		}
		if err != nil {
			return nil, err
		}
		// The edge may also have been closed or re-tagged since.
		if (validAt != vector.NoTemporalFilter && !ed.IsValidAt(validAt)) || !hasTags(ed, tags) {
			continue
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

	ge := e.idx.Graph().AsOf(opts.AsOf)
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

func hasTags(e *core.Edge, tags []uint32) bool {
	for _, t := range tags {
		if !slices.Contains(e.AttrIDs, t) {
			return false
		}
	}
	return true
}
