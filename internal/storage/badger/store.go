package badger

import (
	"encoding/binary"
	"errors"
	"fmt"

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

// GetEdge performs a point lookup by edge ID.
func (s *Store) GetEdge(id uint64) (*core.Edge, error) {
	var edge *core.Edge
	err := s.db.View(func(txn *bg.Txn) error {
		var err error
		edge, err = EdgeInTxn(txn, id)
		return err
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
