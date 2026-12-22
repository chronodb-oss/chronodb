package engine

import (
	"context"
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
	AsOf       int64
	Attributes map[uint32]string // key ID -> required value
	// Tags are IDs of tags that every result must carry, in addition to Attributes.
	Tags        []uint32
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

	tags, ok := e.idx.Bitmaps().TagIDs(opts.Attributes)
	if !ok {
		return &QueryResult{}, nil // no edge carries a tag that was never interned
	}
	tags = append(tags, opts.Tags...)
	vs, err := e.idx.VectorSearchAsOf(queryVec, k, validAt, opts.AsOf, tags)
	if err != nil {
		return nil, err
	}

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

	var start []uint64
	for _, h := range hits {
		start = append(start, h.Edge.Source, h.Edge.Target)
	}
	walkAt := validAt
	if walkAt == vector.NoTemporalFilter {
		walkAt = graph.NoTemporalFilter
	}
	err = e.Walk(context.Background(), opts.AsOf, graph.WalkOptions{
		Start:   start,
		Depth:   min(max(opts.GraphDepth, 1), MaxGraphExpandDepth),
		ValidAt: walkAt,
	}, func(ed *core.Edge, _ int) (bool, error) {
		out.Expanded = append(out.Expanded, ed)
		return true, nil
	})
	if err != nil {
		return nil, fmt.Errorf("expand graph: %w", err)
	}
	return out, nil
}

// Walk follows edges breadth first through the graph as of transaction time asOf (0 means the
// latest state). See graph.Engine.Walk.
func (e *Executor) Walk(ctx context.Context, asOf int64, o graph.WalkOptions, fn func(e *core.Edge, hop int) (bool, error)) error {
	if asOf != 0 {
		if err := e.idx.Settle(asOf); err != nil {
			return err
		}
	}
	return e.idx.Graph().AsOf(asOf).Walk(ctx, o, fn)
}

func hasTags(e *core.Edge, tags []uint32) bool {
	for _, t := range tags {
		if !slices.Contains(e.AttrIDs, t) {
			return false
		}
	}
	return true
}
