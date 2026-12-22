package index

import (
	"errors"
	"fmt"
	"io"
	"sync"
	"sync/atomic"

	"github.com/RoaringBitmap/roaring"
	"github.com/chronodb-oss/chronodb/internal/core"
	"github.com/chronodb-oss/chronodb/internal/index/attribute"
	"github.com/chronodb-oss/chronodb/internal/index/graph"
	"github.com/chronodb-oss/chronodb/internal/index/vector"
	"github.com/chronodb-oss/chronodb/internal/storage/badger"
)

// ErrInvalidInterval is returned when a close or supersede time falls outside the window in
// which the edge is valid.
var ErrInvalidInterval = errors.New("index: time is outside the edge's validity")

// Indexer is the unified index surface for the query executor (graph + attributes + vectors).
type Indexer interface {
	AddEdge(e *core.Edge) error
	Filter(attributes map[uint32]string) (*roaring.Bitmap, error)
	Neighbors(nodeID uint64, relation uint16) ([]uint64, error)
	VectorSearch(q []float32, k int, validAt int64, attrFilter map[uint32]string) ([]vector.SearchResult, error)
}

// CompositeIndexer wires the Badger store, graph engine, bitmap index, and vector index.
//
// Writes are serialized: each one is stamped with a commit time, persisted, then applied to
// the in-memory indexes. The store is the only source of truth; Load rebuilds the rest.
type CompositeIndexer struct {
	store *badger.Store
	ge    *graph.Engine
	reg   *attribute.Registry
	cfg   vector.IndexConfig

	bitmaps atomic.Pointer[attribute.BitmapIndex]
	vectors atomic.Pointer[vector.TemporalVectorIndex]

	ingestMu sync.Mutex // serializes validate+persist+index so dims cannot race
	clock    commitClock
}

// NewCompositeIndexer builds a composite indexer with empty in-memory indexes. Call Load when
// the store already holds edges.
func NewCompositeIndexer(store *badger.Store, reg *attribute.Registry) *CompositeIndexer {
	return NewCompositeIndexerWithConfig(store, reg, vector.DefaultConfig())
}

// NewCompositeIndexerWithConfig builds a composite indexer with the given vector index configuration.
func NewCompositeIndexerWithConfig(store *badger.Store, reg *attribute.Registry, cfg vector.IndexConfig) *CompositeIndexer {
	c := &CompositeIndexer{store: store, ge: graph.NewEngine(store), reg: reg, cfg: cfg}
	c.clock.writer = &c.ingestMu
	c.bitmaps.Store(attribute.NewBitmapIndex(reg))
	c.vectors.Store(vector.NewTemporalVectorIndexFromConfig(cfg))
	return c
}

// Load rebuilds the in-memory indexes from the store and returns every edge ID in use,
// retracted edges included. snapshot, when non-nil, supplies a prebuilt vector graph; whatever
// in it disagrees with the store is corrected. Searches keep using the old indexes until the
// new ones are complete, and keep them if Load fails.
func (c *CompositeIndexer) Load(snapshot io.Reader) ([]uint64, error) {
	c.ingestMu.Lock()
	defer c.ingestMu.Unlock()

	vecs := vector.NewTemporalVectorIndexFromConfig(c.cfg)
	if snapshot != nil {
		if err := vecs.ImportSnapshot(snapshot); err != nil {
			return nil, fmt.Errorf("import snapshot: %w", err)
		}
	}
	bitmaps := attribute.NewBitmapIndex(c.reg)
	live := roaring.New()
	var ids []uint64
	var last int64
	err := c.store.ScanCurrent(func(e *core.Edge) error {
		ids = append(ids, e.ID)
		live.Add(uint32(e.ID))
		last = max(last, e.CommitT)
		c.reg.NoteRelation(e.Relation)
		if err := bitmaps.Apply(e, nil); err != nil {
			return err
		}
		if err := vecs.Add(e); err != nil {
			return fmt.Errorf("index edge %d: %w", e.ID, err)
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	vecs.Retain(live)
	err = c.store.ScanVersions(func(id uint64, rows []badger.VersionRow) error {
		if !live.Contains(uint32(id)) {
			ids = append(ids, id)
		}
		last = max(last, rows[len(rows)-1].CommitT)
		for _, r := range rows {
			if r.Edge != nil {
				c.reg.NoteRelation(r.Edge.Relation)
			}
		}
		vecs.LoadHistory(id, rows)
		return nil
	})
	if err != nil {
		return nil, err
	}
	c.vectors.Store(vecs)
	c.bitmaps.Store(bitmaps)
	c.clock.last = max(c.clock.last, last)
	c.clock.done()
	return ids, nil
}

// AddEdge persists and indexes one edge, stamping its CommitT. See IngestBatch.
func (c *CompositeIndexer) AddEdge(e *core.Edge) error {
	return c.IngestBatch([]*core.Edge{e})
}

// IngestBatch persists edges, then indexes them. It sets CommitT on every edge. An edge whose
// ID already exists becomes the new version of that edge, and the old one stays readable as of
// earlier commit times.
//
// A large batch may be persisted in several transactions. If one fails, the edges before it
// remain stored and indexed.
func (c *CompositeIndexer) IngestBatch(edges []*core.Edge) error {
	if len(edges) == 0 {
		return nil
	}
	c.ingestMu.Lock()
	defer c.ingestMu.Unlock()
	defer c.clock.done()
	if err := c.Vectors().ValidateBatch(edges); err != nil {
		return err
	}
	commitT := c.clock.next()
	for _, e := range edges {
		e.CommitT = commitT
	}
	prevs, err := c.store.PutEdges(edges)
	return errors.Join(err, c.applyLocked(edges[:len(prevs)], prevs))
}

// applyLocked indexes edges that are already durable. Vectors go first: a search reads the
// bitmaps before the vectors, so it never pairs new tags with an old version.
func (c *CompositeIndexer) applyLocked(edges, prevs []*core.Edge) error {
	vecs, bitmaps := c.Vectors(), c.Bitmaps()
	for i, e := range edges {
		c.reg.NoteRelation(e.Relation)
		if err := vecs.Apply(e, prevs[i]); err != nil {
			return err
		}
		if err := bitmaps.Apply(e, prevs[i]); err != nil {
			return err
		}
	}
	return nil
}

// CloseEdge ends an edge's validity at validTo (Unix seconds, exclusive). Closing an edge again
// at the same time changes nothing.
func (c *CompositeIndexer) CloseEdge(id uint64, validTo int64) error {
	c.ingestMu.Lock()
	defer c.ingestMu.Unlock()
	defer c.clock.done()
	cur, err := c.store.GetEdge(id)
	if err != nil {
		return err
	}
	if validTo <= cur.ValidFrom {
		return fmt.Errorf("%w: valid_to %d must be greater than valid_from %d", ErrInvalidInterval, validTo, cur.ValidFrom)
	}
	if validTo == cur.ValidTo {
		return nil
	}
	closed := *cur
	closed.ValidTo, closed.CommitT = validTo, c.clock.next()
	edges := []*core.Edge{&closed}
	prevs, err := c.store.PutEdgesAtomic(edges)
	if err != nil {
		return err
	}
	return c.applyLocked(edges, prevs)
}

// Supersede closes edge id at `at` (Unix seconds) and opens next from that moment, in one
// atomic write: no reader, and no crash, can observe one without the other.
//
// build receives the edge being closed and returns its successor, which must have a new ID.
// The successor starts at `at` and, unless it sets ValidTo, ends when the old edge would have.
func (c *CompositeIndexer) Supersede(id uint64, at int64, build func(old *core.Edge) *core.Edge) (*core.Edge, error) {
	c.ingestMu.Lock()
	defer c.ingestMu.Unlock()
	defer c.clock.done()
	cur, err := c.store.GetEdge(id)
	if err != nil {
		return nil, err
	}
	if at <= cur.ValidFrom || at >= cur.ValidTo {
		return nil, fmt.Errorf("%w: %d is not inside (%d, %d)", ErrInvalidInterval, at, cur.ValidFrom, cur.ValidTo)
	}
	next := build(cur)
	if next.ID == 0 || next.ID == id {
		return nil, fmt.Errorf("index: successor of edge %d needs an ID of its own", id)
	}
	next.ValidFrom = at
	if next.ValidTo == 0 {
		next.ValidTo = cur.ValidTo
	}
	if next.ValidTo <= at {
		return nil, fmt.Errorf("%w: successor ends at %d, before it starts at %d", ErrInvalidInterval, next.ValidTo, at)
	}
	if err := c.Vectors().ValidateBatch([]*core.Edge{next}); err != nil {
		return nil, err
	}
	closed := *cur
	closed.ValidTo, closed.CommitT = at, c.clock.next()
	next.CommitT = closed.CommitT
	edges := []*core.Edge{&closed, next}
	prevs, err := c.store.PutEdgesAtomic(edges)
	if err != nil {
		return nil, err
	}
	return next, c.applyLocked(edges, prevs)
}

// RetractEdge withdraws an edge from current results but keeps its history. Returns false if
// there was no current version.
func (c *CompositeIndexer) RetractEdge(id uint64) (bool, error) {
	c.ingestMu.Lock()
	defer c.ingestMu.Unlock()
	defer c.clock.done()
	commitT := c.clock.next()
	last, err := c.store.RetractEdge(id, commitT)
	if errors.Is(err, badger.ErrEdgeNotFound) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	c.Vectors().Retract(last, commitT)
	c.Bitmaps().Remove(last)
	return true, nil
}

// DeleteEdge erases an edge and its whole history from the store and all indexes.
func (c *CompositeIndexer) DeleteEdge(id uint64) (bool, error) {
	c.ingestMu.Lock()
	defer c.ingestMu.Unlock()
	last, deleted, err := c.store.DeleteEdge(id)
	if err != nil || !deleted {
		return false, err
	}
	c.Vectors().Remove(id)
	if last != nil {
		c.Bitmaps().Remove(last)
	}
	return true, nil
}

// Settle waits until the database state as of transaction time asOf is final. Call it before
// reading with asOf; it returns ErrFutureAsOf for times that have not happened yet.
func (c *CompositeIndexer) Settle(asOf int64) error { return c.clock.settle(asOf) }

// Filter delegates to the bitmap index.
func (c *CompositeIndexer) Filter(attributes map[uint32]string) (*roaring.Bitmap, error) {
	return c.Bitmaps().Filter(attributes)
}

// Neighbors delegates to the graph engine (no temporal filter).
func (c *CompositeIndexer) Neighbors(nodeID uint64, relation uint16) ([]uint64, error) {
	return c.ge.Neighbors(nodeID, relation)
}

// Store returns the underlying Badger store.
func (c *CompositeIndexer) Store() *badger.Store { return c.store }

// Graph returns the graph engine.
func (c *CompositeIndexer) Graph() *graph.Engine { return c.ge }

// Bitmaps returns the bitmap index.
func (c *CompositeIndexer) Bitmaps() *attribute.BitmapIndex { return c.bitmaps.Load() }

// Vectors returns the temporal vector index.
func (c *CompositeIndexer) Vectors() *vector.TemporalVectorIndex { return c.vectors.Load() }

// VectorSearch runs fused attribute (bitmap) + temporal + HNSW vector search over the latest
// state. Pass nil or empty attrFilter to skip attribute filtering.
func (c *CompositeIndexer) VectorSearch(q []float32, k int, validAt int64, attrFilter map[uint32]string) ([]vector.SearchResult, error) {
	tags, ok := c.Bitmaps().TagIDs(attrFilter)
	if !ok {
		return nil, nil
	}
	return c.VectorSearchAsOf(q, k, validAt, 0, tags)
}

// VectorSearchAsOf returns the k nearest edges that carry every tag, in the state at transaction
// time asOf (Unix nanoseconds; 0 means the latest). Call Settle(asOf) first.
func (c *CompositeIndexer) VectorSearchAsOf(q []float32, k int, validAt, asOf int64, tags []uint32) ([]vector.SearchResult, error) {
	v := vector.View{ValidAt: validAt, AsOf: asOf}
	if len(tags) > 0 {
		v.Tags, v.Members = tags, c.Bitmaps().Members(tags)
	}
	return c.Vectors().SearchView(q, k, v)
}
