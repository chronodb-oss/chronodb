package graph

import (
	"github.com/chronodb-oss/chronodb/internal/core"
	"github.com/chronodb-oss/chronodb/internal/storage/badger"
)

// Engine provides graph traversal over the Badger-backed adjacency indices.
type Engine struct {
	store *badger.Store
	asOf  int64 // transaction time of every read; 0 = latest
}

// NewEngine constructs a graph engine bound to the given store.
func NewEngine(store *badger.Store) *Engine {
	return &Engine{store: store}
}

// AsOf returns an engine that reads the graph as the database knew it at transaction time asOf
// (Unix nanoseconds). Zero means the latest state.
func (g *Engine) AsOf(asOf int64) *Engine { return &Engine{store: g.store, asOf: asOf} }

// ForwardIter returns an iterator over outgoing edges from nodeID.
// relation 0 matches any relation. validAt is Unix seconds (see core.NowValidTime).
func (g *Engine) ForwardIter(nodeID uint64, validAt int64, relation uint16) EdgeIterator {
	return newAdjacencyIter(g.store, nodeID, false, validAt, g.asOf, relation)
}

// ReverseIter returns an iterator over incoming edges to nodeID.
func (g *Engine) ReverseIter(nodeID uint64, validAt int64, relation uint16) EdgeIterator {
	return newAdjacencyIter(g.store, nodeID, true, validAt, g.asOf, relation)
}

// Neighbors returns target node IDs for all outgoing edges from nodeID (no temporal filter).
func (g *Engine) Neighbors(nodeID uint64, relation uint16) ([]uint64, error) {
	return g.neighborsDrain(nodeID, relation, NoTemporalFilter)
}

// NeighborsAt returns target node IDs for outgoing edges valid at validAt.
func (g *Engine) NeighborsAt(nodeID uint64, relation uint16, validAt int64) ([]uint64, error) {
	return g.neighborsDrain(nodeID, relation, validAt)
}

func (g *Engine) neighborsDrain(nodeID uint64, relation uint16, validAt int64) (out []uint64, err error) {
	it := g.ForwardIter(nodeID, validAt, relation)
	defer func() {
		if cerr := it.Close(); cerr != nil && err == nil {
			out, err = nil, cerr
		}
	}()

	for it.Next() {
		e := it.Edge()
		out = append(out, e.Target)
	}
	return out, it.Err()
}

// NeighborsReverse returns source node IDs for incoming edges to nodeID.
func (g *Engine) NeighborsReverse(nodeID uint64, relation uint16, validAt int64) (out []uint64, err error) {
	it := g.ReverseIter(nodeID, validAt, relation)
	defer func() {
		if cerr := it.Close(); cerr != nil && err == nil {
			out, err = nil, cerr
		}
	}()

	for it.Next() {
		e := it.Edge()
		out = append(out, e.Source)
	}
	return out, it.Err()
}

// ForwardIterNow is ForwardIter evaluated at the current valid time.
func (g *Engine) ForwardIterNow(nodeID uint64, relation uint16) EdgeIterator {
	return g.ForwardIter(nodeID, core.NowValidTime(), relation)
}
