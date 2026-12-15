package engine

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"

	"github.com/chronodb-oss/chronodb/internal/core"
	"github.com/chronodb-oss/chronodb/internal/index"
	"github.com/chronodb-oss/chronodb/internal/index/attribute"
	"github.com/chronodb-oss/chronodb/internal/index/vector"
	"github.com/chronodb-oss/chronodb/internal/storage/badger"
)

const hnswSnapshotFile = "hnsw.snap"

// ErrExportDestinationEmpty is returned when ExportVectorSnapshot is called with an empty path.
var ErrExportDestinationEmpty = errors.New("destination path is empty")

// ErrExportDestinationIsDir is returned when the destination path exists and is a directory.
var ErrExportDestinationIsDir = errors.New("destination path must be a file, not a directory")

// DB owns the Badger store, attribute registry, composite indexer, and ID generation.
type DB struct {
	store *badger.Store
	reg   *attribute.Registry
	idx   *index.CompositeIndexer
	ids   *IDGen
	dir   string
}

// Open opens or creates a database at dir, hydrates the registry and vector index,
// and seeds the monotonic ID generator from the max existing edge ID.
func Open(dir string) (*DB, error) {
	return OpenWithConfig(dir, vector.DefaultConfig())
}

// OpenWithConfig opens or creates a database using the given vector index configuration.
func OpenWithConfig(dir string, cfg vector.IndexConfig) (*DB, error) {
	return OpenWithConfigAndStore(dir, cfg, badger.DefaultOpenOptions())
}

// OpenWithConfigAndStore opens a database with explicit Badger store options (e.g. SyncWrites: false for benchmarks).
func OpenWithConfigAndStore(dir string, cfg vector.IndexConfig, st badger.OpenOptions) (*DB, error) {
	store, err := badger.OpenWithOptions(dir, st)
	if err != nil {
		return nil, fmt.Errorf("engine open: %w", err)
	}
	reg := attribute.NewRegistry(store)
	if err := reg.Hydrate(); err != nil {
		_ = store.Close()
		return nil, fmt.Errorf("registry hydrate: %w", err)
	}
	idx := index.NewCompositeIndexerWithConfig(store, reg, cfg)
	snapPath := filepath.Join(dir, hnswSnapshotFile)
	if _, statErr := os.Stat(snapPath); statErr == nil {
		f, err := os.Open(snapPath)
		if err != nil {
			idx.Close()
			_ = store.Close()
			return nil, fmt.Errorf("open snapshot: %w", err)
		}
		_, impErr := idx.Vectors().ImportSnapshot(f)
		_ = f.Close()
		if impErr != nil {
			// Failed import does not apply partial graph/meta to the index (see
			// TemporalVectorIndex.ImportSnapshot). Replace with a fresh index and
			// rebuild from e: keys; Hydrate is a single ordered scan, and Add
			// replaces by edge ID if the same key appears twice.
			idx.SetVectors(vector.NewTemporalVectorIndexFromConfig(cfg))
			if err := vector.Hydrate(store, idx.Vectors()); err != nil {
				idx.Close()
				_ = store.Close()
				return nil, fmt.Errorf("vector hydrate after bad snapshot: %w", err)
			}
		} else {
			last := idx.Vectors().MaxCommitT()
			if err := store.StreamEdgesAfterCommit(last, func(e *core.Edge) error {
				if len(e.Vector) == 0 && len(e.VectorFloat) == 0 {
					return nil
				}
				return idx.Vectors().Add(e)
			}); err != nil {
				idx.Close()
				_ = store.Close()
				return nil, fmt.Errorf("vector delta catch-up: %w", err)
			}
		}
	} else if errors.Is(statErr, os.ErrNotExist) {
		if err := vector.Hydrate(store, idx.Vectors()); err != nil {
			idx.Close()
			_ = store.Close()
			return nil, fmt.Errorf("vector hydrate: %w", err)
		}
	} else {
		idx.Close()
		_ = store.Close()
		return nil, fmt.Errorf("stat snapshot: %w", statErr)
	}
	if _, err := store.MigrateLegacyGraphKeys(); err != nil {
		idx.Close()
		_ = store.Close()
		return nil, fmt.Errorf("migrate legacy graph keys: %w", err)
	}
	if err := reconcileVectors(store, idx.Vectors()); err != nil {
		idx.Close()
		_ = store.Close()
		return nil, fmt.Errorf("reconcile vectors: %w", err)
	}
	existing, err := scanEdgeIDs(store)
	if err != nil {
		idx.Close()
		_ = store.Close()
		return nil, err
	}
	return &DB{
		store: store,
		reg:   reg,
		idx:   idx,
		ids:   NewIDGen(existing),
		dir:   dir,
	}, nil
}

func scanEdgeIDs(store *badger.Store) ([]uint64, error) {
	var ids []uint64
	err := store.StreamKeys(badger.PrefixEdge, func(k, _ []byte) error {
		if len(k) < 10 {
			return nil
		}
		ids = append(ids, badger.DecodeEdgeKey(k))
		return nil
	})
	return ids, err
}

// reconcileVectors makes the in-memory vector index match stored edges that have vectors:
// removes ghosts (in index but not in store) and indexes missing stored edges.
func reconcileVectors(store *badger.Store, vecs *vector.TemporalVectorIndex) error {
	stored := make(map[uint64]*core.Edge)
	err := store.StreamEdgesByPrefix(badger.PrefixEdge, 0, func(e *core.Edge) error {
		if len(e.Vector) == 0 && len(e.VectorFloat) == 0 {
			return nil
		}
		stored[e.ID] = e
		return nil
	})
	if err != nil {
		return err
	}
	for _, id := range vecs.IndexedIDs() {
		if _, ok := stored[id]; !ok {
			vecs.Remove(id)
		}
	}
	for id, e := range stored {
		if vecs.Has(id) {
			continue
		}
		if err := vecs.Add(e); err != nil {
			return fmt.Errorf("re-index edge %d: %w", id, err)
		}
	}
	return nil
}

// Close writes the HNSW snapshot (atomic rename), stops the composite indexer (flushes bitmap
// merge operators), then closes the registry hook and Badger. Every step runs even if an
// earlier one fails; the returned error joins all failures. A failed snapshot is not data
// loss (the next Open replays edges committed after the previous snapshot), but it is reported.
func (db *DB) Close() error {
	var errs []error
	if db.dir != "" && db.idx != nil {
		if err := db.writeSnapshot(); err != nil {
			errs = append(errs, fmt.Errorf("write hnsw snapshot: %w", err))
		}
	}
	if db.idx != nil {
		db.idx.Close()
	}
	if db.reg != nil {
		db.reg.Close()
	}
	if db.store != nil {
		if err := db.store.Close(); err != nil {
			errs = append(errs, fmt.Errorf("close store: %w", err))
		}
	}
	return errors.Join(errs...)
}

func (db *DB) writeSnapshot() error {
	tmp := filepath.Join(db.dir, hnswSnapshotFile+".tmp")
	final := filepath.Join(db.dir, hnswSnapshotFile)
	f, err := os.Create(tmp)
	if err != nil {
		return err
	}
	if err := db.idx.Vectors().ExportSnapshot(f); err != nil {
		_ = f.Close()
		_ = os.Remove(tmp)
		return err
	}
	if err := f.Close(); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	return os.Rename(tmp, final)
}

// Store returns the underlying Badger store.
func (db *DB) Store() *badger.Store { return db.store }

// DataDir returns the database directory passed to Open (may be empty in tests).
func (db *DB) DataDir() string { return db.dir }

// DiskUsageBytes sums file sizes under the database directory (recursive).
func (db *DB) DiskUsageBytes() (uint64, error) {
	if db.dir == "" {
		return 0, nil
	}
	var sum uint64
	err := filepath.WalkDir(db.dir, func(_ string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			return nil
		}
		fi, err := d.Info()
		if err != nil {
			return err
		}
		sum += uint64(fi.Size())
		return nil
	})
	return sum, err
}

// Registry returns the attribute registry.
func (db *DB) Registry() *attribute.Registry { return db.reg }

// Indexer returns the composite indexer.
func (db *DB) Indexer() *index.CompositeIndexer { return db.idx }

// NextEdgeID allocates a new edge ID (monotonic with gap-fill).
func (db *DB) NextEdgeID() uint64 { return db.ids.Next() }

// ObserveEdgeID ensures explicit client IDs are skipped by NextEdgeID.
func (db *DB) ObserveEdgeID(id uint64) { db.ids.Observe(id) }

// ReleaseEdgeID returns an ID to the free pool after deletion.
func (db *DB) ReleaseEdgeID(id uint64) { db.ids.Release(id) }

// ReconcileVectors forces store↔index consistency (e.g. after RestoreSnapshot).
func (db *DB) ReconcileVectors() error {
	return reconcileVectors(db.store, db.idx.Vectors())
}

// Executor builds the fused-query executor for this database.
func (db *DB) Executor() *Executor {
	return NewExecutor(db.idx)
}

// ExportVectorSnapshot writes the current HNSW vector index to dst using an atomic rename.
// snapshotID is a new opaque identifier for this export; sizeBytes is the final file size.
func (db *DB) ExportVectorSnapshot(dst string) (snapshotID string, sizeBytes uint64, err error) {
	if dst == "" {
		return "", 0, ErrExportDestinationEmpty
	}
	dst = filepath.Clean(dst)
	dir := filepath.Dir(dst)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return "", 0, fmt.Errorf("mkdir export parent: %w", err)
	}
	if st, statErr := os.Stat(dst); statErr == nil && st.IsDir() {
		return "", 0, ErrExportDestinationIsDir
	}
	var idBytes [16]byte
	if _, err := rand.Read(idBytes[:]); err != nil {
		return "", 0, fmt.Errorf("snapshot id: %w", err)
	}
	snapshotID = hex.EncodeToString(idBytes[:])

	f, err := os.CreateTemp(dir, "chronodb-snap-*.tmp")
	if err != nil {
		return "", 0, fmt.Errorf("create temp export: %w", err)
	}
	tmpPath := f.Name()
	ok := false
	defer func() {
		if !ok {
			_ = os.Remove(tmpPath)
		}
	}()
	if err := db.idx.Vectors().ExportSnapshot(f); err != nil {
		_ = f.Close()
		return "", 0, fmt.Errorf("export snapshot: %w", err)
	}
	if err := f.Close(); err != nil {
		return "", 0, fmt.Errorf("close temp export: %w", err)
	}
	if err := os.Rename(tmpPath, dst); err != nil {
		return "", 0, fmt.Errorf("rename export: %w", err)
	}
	ok = true
	st, err := os.Stat(dst)
	if err != nil {
		return "", 0, fmt.Errorf("stat export: %w", err)
	}
	return snapshotID, uint64(st.Size()), nil
}
