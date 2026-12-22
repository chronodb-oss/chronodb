package graph

import (
	"context"
	"encoding/binary"
	"errors"
	"slices"

	"github.com/chronodb-oss/chronodb/internal/core"
	"github.com/chronodb-oss/chronodb/internal/storage/badger"
	bg "github.com/dgraph-io/badger/v4"
)

// EdgeIterator streams graph adjacency edges without loading the full neighborhood.
type EdgeIterator interface {
	Next() bool
	Edge() *core.Edge
	Err() error
	Close() error
}

// NoTemporalFilter is passed as validAt to skip ValidFrom/ValidTo checks (all edges in index).
const NoTemporalFilter int64 = -1

// adjacencyIter yields the edges on one side of a node.
//
// Filtering strategy (eliminates unnecessary edge blob loads):
//  1. Relation is part of the key prefix, so other relations are never read.
//  2. For current reads, validity is decoded from the 24-byte index value
//     (EdgeID+ValidFrom+ValidTo). As-of reads skip this step, since the indexed window belongs
//     to the current version.
//  3. Only then is the edge loaded, at the requested version.
type adjacencyIter struct {
	store    *badger.Store
	prefixes [][]byte // key ranges to scan, in order
	reverse  bool
	validAt  int64
	asOf     int64 // transaction time; 0 = latest

	ctx      context.Context // nil = never canceled
	steps    int
	txn      *bg.Txn
	borrowed bool // txn belongs to the caller
	it       *bg.Iterator
	seen     map[uint64]struct{} // as-of only: an edge can appear in both families
	cur      *core.Edge
	err      error
	closed   bool
}

// NewForwardIterator creates an iterator over outgoing edges from source.
// If relation is non-zero, only edges with that relation are yielded.
// validAt is Unix seconds; NoTemporalFilter yields edges regardless of validity.
func NewForwardIterator(store *badger.Store, source uint64, validAt int64, relation uint16) EdgeIterator {
	return newAdjacencyIter(store, source, false, validAt, 0, relation)
}

// NewReverseIterator creates an iterator over incoming edges to target.
func NewReverseIterator(store *badger.Store, target uint64, validAt int64, relation uint16) EdgeIterator {
	return newAdjacencyIter(store, target, true, validAt, 0, relation)
}

// newAdjacencyIter yields edges with any of the given relations. None, or a 0 among them, means
// every relation.
func newAdjacencyIter(store *badger.Store, node uint64, reverse bool, validAt, asOf int64, relations ...uint16) *adjacencyIter {
	a := &adjacencyIter{store: store, reverse: reverse, validAt: validAt, asOf: asOf}
	current, past := badger.PrefixGraph, badger.PrefixPastGraph
	if reverse {
		current, past = badger.PrefixReverseGraph, badger.PrefixPastReverseGraph
	}
	families := [][]byte{current}
	if asOf != 0 {
		families = append(families, past)
		a.seen = make(map[uint64]struct{})
	}
	relations = slices.Compact(slices.Sorted(slices.Values(relations)))
	for _, family := range families {
		prefix := badger.AdjacencyPrefix(family, node)
		if len(relations) == 0 || slices.Contains(relations, 0) {
			a.prefixes = append(a.prefixes, prefix)
			continue
		}
		for _, rel := range relations {
			a.prefixes = append(a.prefixes, binary.BigEndian.AppendUint16(slices.Clip(prefix), rel))
		}
	}
	return a
}

// seek positions the iterator on an unread key, moving to the next family when one runs out.
func (a *adjacencyIter) seek() bool {
	for len(a.prefixes) > 0 {
		prefix := a.prefixes[0]
		if a.it == nil {
			if a.txn == nil {
				a.txn = a.store.DB().NewTransaction(false)
			}
			opts := bg.DefaultIteratorOptions
			opts.Prefix = prefix
			opts.PrefetchValues = false // values are 24 bytes, stored with the keys
			a.it = a.txn.NewIterator(opts)
			a.it.Seek(prefix)
		}
		if a.it.ValidForPrefix(prefix) {
			return true
		}
		a.it.Close()
		a.it = nil
		a.prefixes = a.prefixes[1:]
	}
	return false
}

func (a *adjacencyIter) Next() bool {
	if a.err != nil || a.closed {
		return false
	}
	for a.seek() {
		if a.steps++; a.ctx != nil && a.steps%256 == 0 && a.ctx.Err() != nil {
			a.err = a.ctx.Err()
			return false
		}
		// Badger reuses items, so finish with this one before advancing.
		e, err := a.load(a.it.Item())
		if err != nil {
			a.err = err
			return false
		}
		a.it.Next()
		if e != nil {
			a.cur = e
			return true
		}
	}
	return false
}

// load returns the edge behind one index entry, or nil if it does not match.
func (a *adjacencyIter) load(item *bg.Item) (*core.Edge, error) {
	near, rel, far := badger.DecodeGraphKey(item.Key()) // r: keys share the layout
	if a.asOf != 0 {
		return a.loadAsOf(badger.DecodeGraphEdgeID(item.Key()), near, rel, far)
	}
	var id uint64
	var from, to int64
	if err := item.Value(func(v []byte) error {
		if len(v) < badger.GraphValueSize {
			return errors.New("graph: short index value")
		}
		id, from, to = badger.DecodeGraphValue(v)
		return nil
	}); err != nil {
		return nil, err
	}
	if a.validAt != NoTemporalFilter && !core.ValidAt(from, to, a.validAt) {
		return nil, nil
	}
	e, err := badger.EdgeInTxn(a.txn, id)
	if errors.Is(err, badger.ErrEdgeNotFound) {
		return nil, nil
	}
	return e, err
}

func (a *adjacencyIter) loadAsOf(id, near uint64, rel uint16, far uint64) (*core.Edge, error) {
	if _, ok := a.seen[id]; ok {
		return nil, nil
	}
	e, err := badger.EdgeAsOfInTxn(a.txn, id, a.asOf)
	if errors.Is(err, badger.ErrEdgeNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	// The entry may describe another version's endpoints.
	source, target := near, far
	if a.reverse {
		source, target = far, near
	}
	if e.Source != source || e.Target != target || e.Relation != rel {
		return nil, nil
	}
	if a.validAt != NoTemporalFilter && !e.IsValidAt(a.validAt) {
		return nil, nil
	}
	a.seen[id] = struct{}{}
	return e, nil
}

func (a *adjacencyIter) Edge() *core.Edge { return a.cur }

func (a *adjacencyIter) Err() error { return a.err }

func (a *adjacencyIter) Close() error {
	if a.closed {
		return nil
	}
	a.closed = true
	if a.it != nil {
		a.it.Close()
	}
	if a.txn != nil && !a.borrowed {
		a.txn.Discard()
	}
	return nil
}
