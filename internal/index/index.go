package index

import (
	"sync"

	"github.com/RoaringBitmap/roaring"
	"github.com/chronodb-oss/chronodb/internal/core"
	"github.com/chronodb-oss/chronodb/internal/index/attribute"
	"github.com/chronodb-oss/chronodb/internal/index/graph"
	"github.com/chronodb-oss/chronodb/internal/index/vector"
	"github.com/chronodb-oss/chronodb/internal/storage/badger"
)

// Indexer is the unified index surface for the query executor (graph + attributes + vectors).
type Indexer interface {
	AddEdge(e *core.Edge) error
	Filter(attributes map[uint32]string) (*roaring.Bitmap, error)
	Neighbors(nodeID uint64, relation uint16) ([]uint64, error)
	VectorSearch(q []float32, k int, validAt int64, attrFilter map[uint32]string) ([]vector.SearchResult, error)
}

// CompositeIndexer wires the Badger store, graph engine, bitmap index, and vector index.
type CompositeIndexer struct {
	store    *badger.Store
	ge       *graph.Engine
	bitmaps  *attribute.BitmapIndex
	vectors  *vector.TemporalVectorIndex
	ingestMu sync.Mutex // serializes ValidateBatch+persist+index so dims cannot race
}

// NewCompositeIndexer builds a composite indexer. The bitmap index must share the same store.
func NewCompositeIndexer(store *badger.Store, reg *attribute.Registry) *CompositeIndexer {
	return NewCompositeIndexerWithConfig(store, reg, vector.DefaultConfig())
}

// NewCompositeIndexerWithConfig builds a composite indexer with the given vector index configuration.
func NewCompositeIndexerWithConfig(store *badger.Store, reg *attribute.Registry, cfg vector.IndexConfig) *CompositeIndexer {
	return &CompositeIndexer{
		store:   store,
		ge:      graph.NewEngine(store),
		bitmaps: attribute.NewBitmapIndex(reg, store),
		vectors: vector.NewTemporalVectorIndexFromConfig(cfg),
	}
}

// AddEdge persists the edge, updates Roaring bitmaps for AttrIDs, and indexes non-empty vectors.
func (c *CompositeIndexer) AddEdge(e *core.Edge) error {
	c.ingestMu.Lock()
	defer c.ingestMu.Unlock()
	if err := c.vectors.ValidateBatch([]*core.Edge{e}); err != nil {
		return err
	}
	if err := c.store.PutEdge(e); err != nil {
		return err
	}
	if len(e.AttrIDs) > 0 {
		if err := c.bitmaps.AddEdge(e); err != nil {
			return err
		}
	}
	return c.vectors.Add(e)
}

// IngestBatch persists edges with PutEdgesBatch, then applies bitmap and vector indexing in edge order
// (equivalent to calling AddEdge for each edge, but with batched disk writes).
// PutEdgesBatch completes before any in-memory indexing so a crash cannot leave the vector index
// ahead of persisted edges. Bitmap and vector updates stay sequential so a failure leaves a clear prefix.
func (c *CompositeIndexer) IngestBatch(edges []*core.Edge) error {
	if len(edges) == 0 {
		return nil
	}
	c.ingestMu.Lock()
	defer c.ingestMu.Unlock()
	if err := c.vectors.ValidateBatch(edges); err != nil {
		return err
	}
	if err := c.store.PutEdgesBatch(edges); err != nil {
		return err
	}
	for _, e := range edges {
		if len(e.AttrIDs) > 0 {
			if err := c.bitmaps.AddEdge(e); err != nil {
				return err
			}
		}
	}
	return c.vectors.AddBatch(edges)
}

// DeleteEdge removes an edge from persistent storage and all in-memory indexes.
func (c *CompositeIndexer) DeleteEdge(id uint64) (bool, error) {
	c.ingestMu.Lock()
	defer c.ingestMu.Unlock()
	e, deleted, err := c.store.DeleteEdge(id)
	if err != nil {
		return false, err
	}
	if !deleted {
		return false, nil
	}
	if e != nil && len(e.AttrIDs) > 0 {
		if err := c.bitmaps.RemoveEdge(e); err != nil {
			return false, err
		}
	}
	c.vectors.Remove(id)
	return true, nil
}

// CloseEdge sets ValidTo/CommitT on a stored edge and updates the vector index.
// If the edge is stored but missing from the vector index, it is re-indexed.
func (c *CompositeIndexer) CloseEdge(e *core.Edge) error {
	c.ingestMu.Lock()
	defer c.ingestMu.Unlock()
	if err := c.store.PutEdge(e); err != nil {
		return err
	}
	if c.vectors.Has(e.ID) {
		return c.vectors.UpdateTemporalMeta(e.ID, e.ValidFrom, e.ValidTo, e.CommitT)
	}
	return c.vectors.Add(e)
}

// Filter delegates to the bitmap index.
func (c *CompositeIndexer) Filter(attributes map[uint32]string) (*roaring.Bitmap, error) {
	return c.bitmaps.Filter(attributes)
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
func (c *CompositeIndexer) Bitmaps() *attribute.BitmapIndex { return c.bitmaps }

// Vectors returns the temporal vector index.
func (c *CompositeIndexer) Vectors() *vector.TemporalVectorIndex { return c.vectors }

// SetVectors replaces the temporal vector index (e.g. after failed snapshot load + rebuild).
func (c *CompositeIndexer) SetVectors(v *vector.TemporalVectorIndex) { c.vectors = v }

// VectorSearch runs fused attribute (bitmap) + temporal + HNSW vector search.
// Pass nil or empty attrFilter to skip attribute filtering.
func (c *CompositeIndexer) VectorSearch(q []float32, k int, validAt int64, attrFilter map[uint32]string) ([]vector.SearchResult, error) {
	var bm *roaring.Bitmap
	if len(attrFilter) > 0 {
		var err error
		bm, err = c.bitmaps.Filter(attrFilter)
		if err != nil {
			return nil, err
		}
	}
	return c.vectors.Search(q, k, validAt, bm)
}

// Close flushes pending bitmap merge operators. Call before closing the store.
func (c *CompositeIndexer) Close() { c.bitmaps.Close() }
