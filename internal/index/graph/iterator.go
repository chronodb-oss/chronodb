package graph

import (
	"errors"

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

// temporalHit checks denormalized ValidFrom/ValidTo from the graph index value.
func temporalHit(validAt, validFrom, validTo int64) bool {
	if validAt == NoTemporalFilter {
		return true
	}
	return core.ValidAt(validFrom, validTo, validAt)
}

// forwardIter iterates outgoing edges from a source node (g: prefix).
//
// Filtering strategy (eliminates unnecessary Edge blob loads):
//  1. Relation — decoded from the key alone; mismatches are skipped with zero
//     value reads.
//  2. Temporal — decoded from the enriched 24-byte index value
//     (EdgeID+ValidFrom+ValidTo); mismatches are skipped without touching e:.
//  3. Only edges that pass both checks incur a full e: point-lookup + Unmarshal.
type forwardIter struct {
	store    *badger.Store
	txn      *bg.Txn
	it       *bg.Iterator
	prefix   []byte
	validAt  int64
	relation uint16 // 0 = any relation
	cur      *core.Edge
	err      error
	closed   bool
}

// NewForwardIterator creates an iterator over outgoing edges from source.
// If relation is non-zero, only edges with that relation are yielded.
// validAt selects bitemporal validity (ValidFrom/ValidTo).
func NewForwardIterator(store *badger.Store, source uint64, validAt int64, relation uint16) EdgeIterator {
	return &forwardIter{
		store:    store,
		prefix:   badger.GraphPrefixForSource(source),
		validAt:  validAt,
		relation: relation,
	}
}

func (f *forwardIter) ensureTxn() error {
	if f.txn != nil {
		return nil
	}
	f.txn = f.store.DB().NewTransaction(false)
	opts := bg.DefaultIteratorOptions
	opts.Prefix = f.prefix
	f.it = f.txn.NewIterator(opts)
	f.it.Seek(f.prefix)
	return nil
}

func (f *forwardIter) Next() bool {
	if f.err != nil || f.closed {
		return false
	}
	if err := f.ensureTxn(); err != nil {
		f.err = err
		return false
	}
	for f.it.ValidForPrefix(f.prefix) {
		item := f.it.Item()
		_, rel, _ := badger.DecodeGraphKey(item.Key())
		f.it.Next()

		// 1. Key-only relation filter — zero I/O for mismatches.
		if f.relation != 0 && rel != f.relation {
			continue
		}

		// 2. Read the enriched index value [EdgeID:8][ValidFrom:8][ValidTo:8].
		var edgeID uint64
		var vFrom, vTo int64
		verr := item.Value(func(v []byte) error {
			if len(v) < badger.GraphValueSize {
				return errors.New("graph: short index value")
			}
			edgeID, vFrom, vTo = badger.DecodeGraphValue(v)
			return nil
		})
		if verr != nil {
			f.err = verr
			continue
		}

		// 3. Value-level temporal filter — skip before touching e: blob.
		if !temporalHit(f.validAt, vFrom, vTo) {
			continue
		}

		// 4. Load full edge only when both relation and temporal pass.
		edgeItem, err := f.txn.Get(badger.EncodeEdgeKey(edgeID))
		if err != nil {
			if errors.Is(err, bg.ErrKeyNotFound) {
				continue
			}
			f.err = err
			return false
		}
		var e *core.Edge
		err = edgeItem.Value(func(val []byte) error {
			var uerr error
			e, uerr = core.Unmarshal(val)
			return uerr
		})
		if err != nil {
			f.err = err
			return false
		}
		f.cur = e
		return true
	}
	return false
}

func (f *forwardIter) Edge() *core.Edge { return f.cur }

func (f *forwardIter) Err() error { return f.err }

func (f *forwardIter) Close() error {
	if f.closed {
		return nil
	}
	f.closed = true
	if f.it != nil {
		f.it.Close()
	}
	if f.txn != nil {
		f.txn.Discard()
	}
	return nil
}

// reverseIter iterates incoming edges to a target node (r: prefix).
// Same lazy filtering strategy as forwardIter (relation from key, temporal from value).
type reverseIter struct {
	store    *badger.Store
	txn      *bg.Txn
	it       *bg.Iterator
	prefix   []byte
	validAt  int64
	relation uint16
	cur      *core.Edge
	err      error
	closed   bool
}

// NewReverseIterator creates an iterator over incoming edges to target.
func NewReverseIterator(store *badger.Store, target uint64, validAt int64, relation uint16) EdgeIterator {
	return &reverseIter{
		store:    store,
		prefix:   badger.ReverseGraphPrefixForTarget(target),
		validAt:  validAt,
		relation: relation,
	}
}

func (r *reverseIter) ensureTxn() error {
	if r.txn != nil {
		return nil
	}
	r.txn = r.store.DB().NewTransaction(false)
	opts := bg.DefaultIteratorOptions
	opts.Prefix = r.prefix
	r.it = r.txn.NewIterator(opts)
	r.it.Seek(r.prefix)
	return nil
}

func (r *reverseIter) Next() bool {
	if r.err != nil || r.closed {
		return false
	}
	if err := r.ensureTxn(); err != nil {
		r.err = err
		return false
	}
	for r.it.ValidForPrefix(r.prefix) {
		item := r.it.Item()
		_, rel, _ := badger.DecodeReverseGraphKey(item.Key())
		r.it.Next()

		if r.relation != 0 && rel != r.relation {
			continue
		}

		var edgeID uint64
		var vFrom, vTo int64
		verr := item.Value(func(v []byte) error {
			if len(v) < badger.GraphValueSize {
				return errors.New("graph: short index value")
			}
			edgeID, vFrom, vTo = badger.DecodeGraphValue(v)
			return nil
		})
		if verr != nil {
			r.err = verr
			r.it.Next()
			continue
		}

		if !temporalHit(r.validAt, vFrom, vTo) {
			continue
		}

		edgeItem, err := r.txn.Get(badger.EncodeEdgeKey(edgeID))
		if err != nil {
			if errors.Is(err, bg.ErrKeyNotFound) {
				continue
			}
			r.err = err
			return false
		}
		var e *core.Edge
		err = edgeItem.Value(func(val []byte) error {
			var uerr error
			e, uerr = core.Unmarshal(val)
			return uerr
		})
		if err != nil {
			r.err = err
			return false
		}
		r.cur = e
		return true
	}
	return false
}

func (r *reverseIter) Edge() *core.Edge { return r.cur }

func (r *reverseIter) Err() error { return r.err }

func (r *reverseIter) Close() error {
	if r.closed {
		return nil
	}
	r.closed = true
	if r.it != nil {
		r.it.Close()
	}
	if r.txn != nil {
		r.txn.Discard()
	}
	return nil
}
