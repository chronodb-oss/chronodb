package engine

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log"
	"os"
	"path/filepath"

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
	typ   vector.IndexType
}

// VectorType returns how this database stores vectors.
func (db *DB) VectorType() vector.IndexType { return db.typ }

// Open opens or creates a database at dir, hydrates the registry and vector index,
// and seeds the monotonic ID generator from the max existing edge ID. It keeps the vector type
// the database already uses; a new one uses SQ8.
func Open(dir string) (*DB, error) {
	return open(dir, vector.DefaultConfig(), nil, badger.DefaultOpenOptions())
}

// OpenWithConfig opens or creates a database using the given vector index configuration. It
// returns ErrVectorType if the database holds vectors of a type other than cfg.Type.
func OpenWithConfig(dir string, cfg vector.IndexConfig) (*DB, error) {
	return OpenWithConfigAndStore(dir, cfg, badger.DefaultOpenOptions())
}

// OpenWithConfigAndStore opens a database with explicit Badger store options (e.g. SyncWrites: false for benchmarks).
func OpenWithConfigAndStore(dir string, cfg vector.IndexConfig, st badger.OpenOptions) (*DB, error) {
	return open(dir, cfg, &cfg.Type, st)
}

// open opens dir with cfg, except that typ decides the vector type (see resolveVectorType).
func open(dir string, cfg vector.IndexConfig, typ *vector.IndexType, st badger.OpenOptions) (*DB, error) {
	store, err := badger.OpenWithOptions(dir, st)
	if err != nil {
		return nil, fmt.Errorf("engine open: %w", err)
	}
	if cfg.Type, err = resolveVectorType(store, typ); err != nil {
		_ = store.Close()
		return nil, fmt.Errorf("engine open: %w", err)
	}
	reg := attribute.NewRegistry(store)
	if err := reg.Hydrate(); err != nil {
		_ = store.Close()
		return nil, fmt.Errorf("registry hydrate: %w", err)
	}
	idx := index.NewCompositeIndexerWithConfig(store, reg, cfg)
	fail := func(what string, err error) (*DB, error) {
		reg.Close()
		_ = store.Close()
		return nil, fmt.Errorf("%s: %w", what, err)
	}
	if _, err := store.MigrateLegacyGraphKeys(); err != nil {
		return fail("migrate legacy graph keys", err)
	}
	if _, err := store.DropLegacyBitmaps(); err != nil {
		return fail("drop legacy bitmaps", err)
	}
	ids, err := loadIndexes(idx, filepath.Join(dir, hnswSnapshotFile))
	if err != nil {
		return fail("load indexes", err)
	}
	return &DB{
		store: store,
		reg:   reg,
		idx:   idx,
		ids:   NewIDGen(ids),
		dir:   dir,
		typ:   cfg.Type,
	}, nil
}

// loadIndexes builds the in-memory indexes, starting from the snapshot at snapPath when it is
// usable. The snapshot only saves time, so a missing or damaged one means a full rebuild.
func loadIndexes(idx *index.CompositeIndexer, snapPath string) ([]uint64, error) {
	f, err := os.Open(snapPath)
	if errors.Is(err, os.ErrNotExist) {
		return idx.Load(nil)
	}
	if err != nil {
		return nil, fmt.Errorf("open snapshot: %w", err)
	}
	ids, err := idx.Load(f)
	_ = f.Close() // read-only
	if err != nil {
		log.Printf("engine: cannot use vector snapshot, rebuilding from the store: %v", err)
		return idx.Load(nil)
	}
	return ids, nil
}

// Close writes the HNSW snapshot (atomic rename), then closes the registry hook and Badger.
// Every step runs even if an earlier one fails; the returned error joins all failures. A failed
// snapshot is not data loss (the next Open rebuilds from the store), but it is reported.
func (db *DB) Close() error {
	var errs []error
	if db.dir != "" && db.idx != nil {
		if err := db.writeSnapshot(); err != nil {
			errs = append(errs, fmt.Errorf("write hnsw snapshot: %w", err))
		}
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

// RestoreVectorSnapshot rebuilds the indexes starting from a vector snapshot, then corrects
// them against the store, so closes and deletes made since the snapshot still hold. Searches
// see the previous indexes until the new ones are ready, and keep them if the restore fails.
func (db *DB) RestoreVectorSnapshot(r io.Reader) error {
	_, err := db.idx.Load(r)
	return err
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
