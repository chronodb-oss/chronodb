package badger

import (
	"encoding/binary"
	"errors"
	"fmt"
	"slices"

	"github.com/chronodb-oss/chronodb/internal/core"
	bg "github.com/dgraph-io/badger/v4"
)

var ErrEdgeNotFound = errors.New("badger: edge not found")

// OpenOptions configures Badger when opening a store.
type OpenOptions struct {
	// SyncWrites enables fsync on every write (safer, slower). Default true via DefaultOpenOptions.
	SyncWrites bool
}

// DefaultOpenOptions returns production-friendly defaults (sync on, quiet logs).
func DefaultOpenOptions() OpenOptions {
	return OpenOptions{SyncWrites: true}
}

// Store wraps a BadgerDB instance and provides atomic VVE read/write operations.
type Store struct {
	db *bg.DB
}

// Open creates or opens a BadgerDB-backed store at the given directory.
func Open(dir string) (*Store, error) {
	return OpenWithOptions(dir, DefaultOpenOptions())
}

// OpenWithOptions creates or opens a store with explicit Badger tuning.
func OpenWithOptions(dir string, o OpenOptions) (*Store, error) {
	opts := bg.DefaultOptions(dir).
		WithLoggingLevel(bg.ERROR).
		WithSyncWrites(o.SyncWrites)
	db, err := bg.Open(opts)
	if err != nil {
		return nil, fmt.Errorf("badger open: %w", err)
	}
	return &Store{db: db}, nil
}

// Close flushes and closes the underlying BadgerDB.
func (s *Store) Close() error {
	return s.db.Close()
}

// DB returns the underlying Badger handle for advanced iterator use (e.g. graph package).
func (s *Store) DB() *bg.DB {
	return s.db
}

// PutEdge atomically writes an edge and all five index keys in a single transaction.
// Graph index values (g: and r:) are enriched with ValidFrom/ValidTo so iterators
// can filter temporally without loading the full Edge blob.
// When replacing an existing edge, previous t:/c:/g:/r: keys for that edge ID are removed
// so DeleteEdge can use exact-key deletes (no full c: prefix scan).
func (s *Store) PutEdge(e *core.Edge) error {
	data, err := core.Marshal(e)
	if err != nil {
		return fmt.Errorf("marshal edge: %w", err)
	}

	graphVal := EncodeGraphValue(e.ID, e.ValidFrom, e.ValidTo)

	return s.db.Update(func(txn *bg.Txn) error {
		prev, err := getEdgeInTxn(txn, e.ID)
		if err != nil {
			return err
		}
		return putEdgeInTxn(txn, e, prev, data, graphVal)
	})
}

func getEdgeInTxn(txn *bg.Txn, id uint64) (*core.Edge, error) {
	item, err := txn.Get(EncodeEdgeKey(id))
	if err != nil {
		if errors.Is(err, bg.ErrKeyNotFound) {
			return nil, nil
		}
		return nil, err
	}
	var edge *core.Edge
	err = item.Value(func(val []byte) error {
		edge, err = core.Unmarshal(val)
		return err
	})
	return edge, err
}

func putEdgeInTxn(txn *bg.Txn, e, prev *core.Edge, data, graphVal []byte) error {
	if prev != nil {
		if err := deleteSecondaryKeys(txn, prev); err != nil {
			return err
		}
	}
	// Drop a legacy 20-byte key only when it belongs to this edge ID (never another version).
	_ = deleteLegacyGraphIfOwned(txn, e)
	if err := txn.Set(EncodeEdgeKey(e.ID), data); err != nil {
		return err
	}
	if err := txn.Set(EncodeGraphKey(e.Source, e.Relation, e.Target, e.ID), graphVal); err != nil {
		return err
	}
	if err := txn.Set(EncodeReverseGraphKey(e.Target, e.Relation, e.Source, e.ID), graphVal); err != nil {
		return err
	}
	if err := txn.Set(EncodeTemporalKey(e.ValidFrom, e.ID), nil); err != nil {
		return err
	}
	if err := txn.Set(EncodeCommitKey(e.CommitT, e.ID), nil); err != nil {
		return err
	}
	return nil
}

func deleteLegacyGraphIfOwned(txn *bg.Txn, e *core.Edge) error {
	fk := EncodeGraphKeyLegacy(e.Source, e.Relation, e.Target)
	if item, err := txn.Get(fk); err == nil {
		_ = item.Value(func(v []byte) error {
			if eid, _, _ := DecodeGraphValue(v); eid == e.ID {
				_ = txn.Delete(fk)
			}
			return nil
		})
	}
	rk := EncodeReverseGraphKeyLegacy(e.Target, e.Relation, e.Source)
	if item, err := txn.Get(rk); err == nil {
		_ = item.Value(func(v []byte) error {
			if eid, _, _ := DecodeGraphValue(v); eid == e.ID {
				_ = txn.Delete(rk)
			}
			return nil
		})
	}
	return nil
}

func deleteSecondaryKeys(txn *bg.Txn, e *core.Edge) error {
	if err := txn.Delete(EncodeGraphKey(e.Source, e.Relation, e.Target, e.ID)); err != nil {
		return err
	}
	if err := txn.Delete(EncodeReverseGraphKey(e.Target, e.Relation, e.Source, e.ID)); err != nil {
		return err
	}
	if err := txn.Delete(EncodeTemporalKey(e.ValidFrom, e.ID)); err != nil {
		return err
	}
	return txn.Delete(EncodeCommitKey(e.CommitT, e.ID))
}

// PutEdgesBatch writes many edges using a Badger WriteBatch (fewer fsyncs than one Update per edge).
func (s *Store) PutEdgesBatch(edges []*core.Edge) error {
	if len(edges) == 0 {
		return nil
	}
	// Resolve previous versions in a read txn so we can drop stale secondary keys.
	prev := make([]*core.Edge, len(edges))
	err := s.db.View(func(txn *bg.Txn) error {
		for i, e := range edges {
			p, err := getEdgeInTxn(txn, e.ID)
			if err != nil {
				return err
			}
			prev[i] = p
		}
		return nil
	})
	if err != nil {
		return err
	}
	wb := s.db.NewWriteBatch()
	defer wb.Cancel()
	for i, e := range edges {
		data, err := core.Marshal(e)
		if err != nil {
			return fmt.Errorf("marshal edge: %w", err)
		}
		graphVal := EncodeGraphValue(e.ID, e.ValidFrom, e.ValidTo)
		if p := prev[i]; p != nil {
			if err := wb.Delete(EncodeGraphKey(p.Source, p.Relation, p.Target, p.ID)); err != nil {
				return err
			}
			if err := wb.Delete(EncodeReverseGraphKey(p.Target, p.Relation, p.Source, p.ID)); err != nil {
				return err
			}
			if err := wb.Delete(EncodeTemporalKey(p.ValidFrom, p.ID)); err != nil {
				return err
			}
			if err := wb.Delete(EncodeCommitKey(p.CommitT, p.ID)); err != nil {
				return err
			}
		}
		if err := wb.Set(EncodeEdgeKey(e.ID), data); err != nil {
			return err
		}
		if err := wb.Set(EncodeGraphKey(e.Source, e.Relation, e.Target, e.ID), graphVal); err != nil {
			return err
		}
		if err := wb.Set(EncodeReverseGraphKey(e.Target, e.Relation, e.Source, e.ID), graphVal); err != nil {
			return err
		}
		if err := wb.Set(EncodeTemporalKey(e.ValidFrom, e.ID), nil); err != nil {
			return err
		}
		if err := wb.Set(EncodeCommitKey(e.CommitT, e.ID), nil); err != nil {
			return err
		}
	}
	return wb.Flush()
}

// GetEdge performs a point lookup by edge ID.
func (s *Store) GetEdge(id uint64) (*core.Edge, error) {
	var edge *core.Edge
	err := s.db.View(func(txn *bg.Txn) error {
		item, err := txn.Get(EncodeEdgeKey(id))
		if err != nil {
			if errors.Is(err, bg.ErrKeyNotFound) {
				return ErrEdgeNotFound
			}
			return err
		}
		return item.Value(func(val []byte) error {
			edge, err = core.Unmarshal(val)
			return err
		})
	})
	return edge, err
}

// ScanKeys iterates over keys with the given prefix and returns up to limit raw key-value pairs.
// This is the foundation for graph adjacency scans, temporal range scans, etc.
func (s *Store) ScanKeys(prefix []byte, limit int) ([]KeyValue, error) {
	var results []KeyValue
	err := s.db.View(func(txn *bg.Txn) error {
		opts := bg.DefaultIteratorOptions
		opts.Prefix = prefix
		it := txn.NewIterator(opts)
		defer it.Close()

		count := 0
		for it.Seek(prefix); it.ValidForPrefix(prefix); it.Next() {
			if limit > 0 && count >= limit {
				break
			}
			item := it.Item()
			key := make([]byte, len(item.Key()))
			copy(key, item.Key())

			var val []byte
			err := item.Value(func(v []byte) error {
				if v != nil {
					val = make([]byte, len(v))
					copy(val, v)
				}
				return nil
			})
			if err != nil {
				return err
			}
			results = append(results, KeyValue{Key: key, Value: val})
			count++
		}
		return nil
	})
	return results, err
}

// StreamKeys allows processing results without allocating a massive slice of KeyValue
func (s *Store) StreamKeys(prefix []byte, fn func(k, v []byte) error) error {
	return s.db.View(func(txn *bg.Txn) error {
		opts := bg.DefaultIteratorOptions
		opts.Prefix = prefix
		it := txn.NewIterator(opts)
		defer it.Close()
		for it.Seek(prefix); it.ValidForPrefix(prefix); it.Next() {
			item := it.Item()
			err := item.Value(func(v []byte) error {
				return fn(item.Key(), v)
			})
			if err != nil {
				return err
			}
		}
		return nil
	})
}

// StreamEdgesByPrefix scans a prefix and resolves each EdgeID to a full Edge struct,
// passing it to the provided callback function. This is memory-efficient for
// large scans and HNSW hydration.
func (s *Store) StreamEdgesByPrefix(prefix []byte, limit int, fn func(*core.Edge) error) error {
	return s.db.View(func(txn *bg.Txn) error {
		opts := bg.DefaultIteratorOptions
		opts.Prefix = prefix
		it := txn.NewIterator(opts)
		defer it.Close()

		count := 0
		for it.Seek(prefix); it.ValidForPrefix(prefix); it.Next() {
			if limit > 0 && count >= limit {
				break
			}

			item := it.Item()

			// 1. Resolve EdgeID from the index value
			var edgeID uint64
			err := item.Value(func(v []byte) error {
				// Skip malformed index entries
				if len(v) < 8 {
					return nil
				}
				edgeID = binary.BigEndian.Uint64(v)
				return nil
			})
			if err != nil {
				return err
			}

			// 2. Fetch full Edge blob in the same transaction
			edgeItem, err := txn.Get(EncodeEdgeKey(edgeID))
			if err != nil {
				// Principal's Note: Log corruption or skip, don't necessarily kill the stream
				continue
			}

			// 3. Unmarshal and execute callback
			err = edgeItem.Value(func(v []byte) error {
				e, err := core.Unmarshal(v)
				if err != nil {
					return err
				}

				count++
				return fn(e)
			})
			if err != nil {
				return err
			}
		}
		return nil
	})
}

// ListEdgesByPrefix is now a clean wrapper around StreamEdgesByPrefix.
func (s *Store) ListEdgesByPrefix(prefix []byte, limit int) ([]*core.Edge, error) {
	// Pre-allocate slice if limit is known to prevent re-allocations
	prealloc := 64
	if limit > 0 {
		prealloc = limit
	}
	edges := make([]*core.Edge, 0, prealloc)

	err := s.StreamEdgesByPrefix(prefix, limit, func(e *core.Edge) error {
		edges = append(edges, e)
		return nil
	})

	return edges, err
}

// ListCommitTimesForEdgeID returns all commit timestamps recorded in the c: index for this edge ID,
// sorted ascending with duplicates removed. Used for lineage; only the latest edge blob is stored at e:<id>.
func (s *Store) ListCommitTimesForEdgeID(edgeID uint64) ([]int64, error) {
	var ts []int64
	err := s.StreamKeys(PrefixCommit, func(k, _ []byte) error {
		ct, id := DecodeCommitKey(k)
		if id != edgeID {
			return nil
		}
		ts = append(ts, ct)
		return nil
	})
	if err != nil {
		return nil, err
	}
	if len(ts) <= 1 {
		return ts, nil
	}
	slices.Sort(ts)
	out := ts[:1]
	for i := 1; i < len(ts); i++ {
		if ts[i] != out[len(out)-1] {
			out = append(out, ts[i])
		}
	}
	return out, nil
}

// RelationHistogram counts edges by Relation field (uint16), scanning all e: keys.
func (s *Store) RelationHistogram() (map[uint16]uint64, error) {
	h := make(map[uint16]uint64)
	err := s.StreamEdgesByPrefix(PrefixEdge, 0, func(e *core.Edge) error {
		h[e.Relation]++
		return nil
	})
	return h, err
}

// StreamEdgesAfterCommit iterates c: index keys with CommitT > lastCommitT (lexicographic order),
// loads each edge by ID, and calls fn. Skips entries where GetEdge fails.
func (s *Store) StreamEdgesAfterCommit(lastCommitT int64, fn func(*core.Edge) error) error {
	return s.db.View(func(txn *bg.Txn) error {
		opts := bg.DefaultIteratorOptions
		opts.Prefix = PrefixCommit
		it := txn.NewIterator(opts)
		defer it.Close()
		start := EncodeCommitKey(lastCommitT+1, 0)
		for it.Seek(start); it.ValidForPrefix(PrefixCommit); it.Next() {
			_, id := DecodeCommitKey(it.Item().Key())
			edgeItem, err := txn.Get(EncodeEdgeKey(id))
			if err != nil {
				if errors.Is(err, bg.ErrKeyNotFound) {
					continue
				}
				return err
			}
			err = edgeItem.Value(func(v []byte) error {
				e, err := core.Unmarshal(v)
				if err != nil {
					return err
				}
				if e.CommitT <= lastCommitT {
					return nil
				}
				return fn(e)
			})
			if err != nil {
				return err
			}
		}
		return nil
	})
}

// DeleteEdge removes one edge row and all secondary index entries for that edge ID.
// Returns the deleted edge for index cleanup, plus a boolean indicating whether it existed.
func (s *Store) DeleteEdge(id uint64) (*core.Edge, bool, error) {
	var deleted *core.Edge
	err := s.db.Update(func(txn *bg.Txn) error {
		item, err := txn.Get(EncodeEdgeKey(id))
		if err != nil {
			if errors.Is(err, bg.ErrKeyNotFound) {
				return nil
			}
			return err
		}
		if err := item.Value(func(v []byte) error {
			e, uerr := core.Unmarshal(v)
			if uerr != nil {
				return uerr
			}
			deleted = e
			return nil
		}); err != nil {
			return err
		}
		if deleted == nil {
			return nil
		}
		if err := txn.Delete(EncodeEdgeKey(id)); err != nil {
			return err
		}
		if err := deleteSecondaryKeys(txn, deleted); err != nil {
			return err
		}
		return deleteLegacyGraphIfOwned(txn, deleted)
	})
	if err != nil {
		return nil, false, err
	}
	if deleted == nil {
		return nil, false, nil
	}
	return deleted, true, nil
}

// MigrateLegacyGraphKeys rewrites 20-byte g:/r: keys (pre edge-ID suffix) into 28-byte keys.
// Safe to call on every Open; returns the number of legacy keys rewritten.
func (s *Store) MigrateLegacyGraphKeys() (int, error) {
	type legacy struct {
		key, val []byte
	}
	var forward, reverse []legacy
	err := s.db.View(func(txn *bg.Txn) error {
		opts := bg.DefaultIteratorOptions
		it := txn.NewIterator(opts)
		defer it.Close()
		for it.Seek(PrefixGraph); it.ValidForPrefix(PrefixGraph); it.Next() {
			item := it.Item()
			if len(item.Key()) != 20 {
				continue
			}
			k := append([]byte(nil), item.Key()...)
			var v []byte
			if err := item.Value(func(val []byte) error {
				v = append([]byte(nil), val...)
				return nil
			}); err != nil {
				return err
			}
			forward = append(forward, legacy{k, v})
		}
		for it.Seek(PrefixReverseGraph); it.ValidForPrefix(PrefixReverseGraph); it.Next() {
			item := it.Item()
			if len(item.Key()) != 20 {
				continue
			}
			k := append([]byte(nil), item.Key()...)
			var v []byte
			if err := item.Value(func(val []byte) error {
				v = append([]byte(nil), val...)
				return nil
			}); err != nil {
				return err
			}
			reverse = append(reverse, legacy{k, v})
		}
		return nil
	})
	if err != nil {
		return 0, err
	}
	if len(forward) == 0 && len(reverse) == 0 {
		return 0, nil
	}
	wb := s.db.NewWriteBatch()
	defer wb.Cancel()
	n := 0
	for _, l := range forward {
		src, rel, tgt := DecodeGraphKey(l.key)
		eid, _, _ := DecodeGraphValue(l.val)
		if err := wb.Set(EncodeGraphKey(src, rel, tgt, eid), l.val); err != nil {
			return n, err
		}
		if err := wb.Delete(l.key); err != nil {
			return n, err
		}
		n++
	}
	for _, l := range reverse {
		tgt, rel, src := DecodeReverseGraphKey(l.key)
		eid, _, _ := DecodeGraphValue(l.val)
		if err := wb.Set(EncodeReverseGraphKey(tgt, rel, src, eid), l.val); err != nil {
			return n, err
		}
		if err := wb.Delete(l.key); err != nil {
			return n, err
		}
		n++
	}
	if err := wb.Flush(); err != nil {
		return n, err
	}
	return n, nil
}

// KeyValue holds a raw key and its value from a prefix scan.
type KeyValue struct {
	Key   []byte
	Value []byte
}
