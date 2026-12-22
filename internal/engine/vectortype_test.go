package engine

import (
	"errors"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/chronodb-oss/chronodb/internal/core"
	"github.com/chronodb-oss/chronodb/internal/index/vector"
	bg "github.com/dgraph-io/badger/v4"
)

// fine differs from unitX by less than SQ8 can represent.
var fine = []float32{1, 0.001, 0, 0}

func openTyped(t *testing.T, dir string, typ vector.IndexType) *DB {
	t.Helper()
	cfg := vector.DefaultConfig()
	cfg.Type = typ
	db, err := OpenWithConfig(dir, cfg)
	if err != nil {
		t.Fatalf("open as %s: %v", typ, err)
	}
	return db
}

func addVectors(t *testing.T, db *DB, vecs ...[]float32) {
	t.Helper()
	for i, v := range vecs {
		e := testEdge(uint64(i+1), nil, 100, core.CurrentValidTo)
		db.Indexer().Vectors().SetVector(e, v)
		if err := db.Executor().AddEdge(e); err != nil {
			t.Fatal(err)
		}
	}
}

func wantRefused(t *testing.T, dir string, typ vector.IndexType) {
	t.Helper()
	cfg := vector.DefaultConfig()
	cfg.Type = typ
	db, err := OpenWithConfig(dir, cfg)
	if err == nil {
		closeTestDB(t, db)
	}
	if !errors.Is(err, ErrVectorType) {
		t.Fatalf("open as %s: err = %v, want ErrVectorType", typ, err)
	}
}

func wantType(t *testing.T, db *DB, want vector.IndexType) {
	t.Helper()
	isFloat := db.Indexer().Vectors().FloatGraph() != nil
	if db.VectorType() != want || isFloat != (want == vector.HNSW_FLAT) {
		t.Fatalf("type = %s (float graph: %v), want %s", db.VectorType(), isFloat, want)
	}
}

func forgetType(t *testing.T, db *DB) {
	t.Helper()
	err := db.Store().DB().Update(func(txn *bg.Txn) error { return txn.Delete([]byte("m:vector_type")) })
	if err != nil {
		t.Fatal(err)
	}
}

// A float32 database opened without naming a type must stay float32 even when a crash left no
// snapshot. Otherwise its vectors would be indexed as SQ8 and later writes stored as SQ8.
func TestFloatDatabaseStaysFloatWithoutSnapshot(t *testing.T) {
	dir := t.TempDir()
	db := openTyped(t, dir, vector.HNSW_FLAT)
	addVectors(t, db, unitX, fine)
	closeTestDB(t, db)
	if err := os.Remove(filepath.Join(dir, hnswSnapshotFile)); err != nil {
		t.Fatal(err)
	}

	db = openTestDB(t, dir)
	defer closeTestDB(t, db)
	wantType(t, db, vector.HNSW_FLAT)
	if got := searchIDs(t, db, fine, QueryOptions{K: 1, ValidAt: 150}); !slices.Equal(got, []uint64{2}) {
		t.Errorf("nearest = %v, want [2]", got)
	}
	e, err := db.Store().GetEdge(2)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(e.VectorFloat, fine) || e.Vector != nil {
		t.Errorf("stored vector = %v / %v, want exactly %v", e.VectorFloat, e.Vector, fine)
	}
}

func TestVectorTypeCannotChangeOnceUsed(t *testing.T) {
	for _, typ := range []vector.IndexType{vector.HNSW_SQ8, vector.HNSW_FLAT} {
		other := vector.HNSW_SQ8 + vector.HNSW_FLAT - typ
		t.Run(typ.String(), func(t *testing.T) {
			dir := t.TempDir()
			db := openTyped(t, dir, typ)
			addVectors(t, db, unitX)
			closeTestDB(t, db)
			wantRefused(t, dir, other)

			// Refusing must leave the database usable.
			db = openTyped(t, dir, typ)
			if got := searchIDs(t, db, unitX, QueryOptions{ValidAt: 150}); len(got) != 1 {
				t.Errorf("search after a refused open: %v", got)
			}
			// History still holds the vector after the edge is retracted.
			if _, err := db.Indexer().RetractEdge(1); err != nil {
				t.Fatal(err)
			}
			closeTestDB(t, db)
			wantRefused(t, dir, other)
		})
	}
}

func TestVectorTypeCanChangeWhileEmpty(t *testing.T) {
	dir := t.TempDir()
	closeTestDB(t, openTestDB(t, dir))
	closeTestDB(t, openTyped(t, dir, vector.HNSW_FLAT))
	db := openTestDB(t, dir)
	wantType(t, db, vector.HNSW_FLAT)
	closeTestDB(t, db)
	db = openTyped(t, dir, vector.HNSW_SQ8)
	defer closeTestDB(t, db)
	wantType(t, db, vector.HNSW_SQ8)
}

// Databases from before the type was recorded are recognized by their vectors.
func TestVectorTypeOfOlderDatabase(t *testing.T) {
	for _, typ := range []vector.IndexType{vector.HNSW_SQ8, vector.HNSW_FLAT} {
		t.Run(typ.String(), func(t *testing.T) {
			dir := t.TempDir()
			db := openTyped(t, dir, typ)
			addVectors(t, db, unitX)
			forgetType(t, db)
			closeTestDB(t, db)
			wantRefused(t, dir, vector.HNSW_SQ8+vector.HNSW_FLAT-typ)

			db = openTestDB(t, dir)
			defer closeTestDB(t, db)
			wantType(t, db, typ)
			if name, err := db.Store().VectorType(); err != nil || name != typ.String() {
				t.Errorf("recorded type = %q, %v", name, err)
			}
		})
	}
}

// A snapshot file of the other type must not change what the database is.
func TestSnapshotOfOtherTypeIsIgnored(t *testing.T) {
	sq8, float := t.TempDir(), t.TempDir()
	db := openTyped(t, sq8, vector.HNSW_SQ8)
	addVectors(t, db, unitX)
	closeTestDB(t, db)
	db = openTyped(t, float, vector.HNSW_FLAT)
	addVectors(t, db, unitX, fine)
	closeTestDB(t, db)
	snap, err := os.ReadFile(filepath.Join(sq8, hnswSnapshotFile))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(float, hnswSnapshotFile), snap, 0o600); err != nil {
		t.Fatal(err)
	}
	db = openTestDB(t, float)
	defer closeTestDB(t, db)
	wantType(t, db, vector.HNSW_FLAT)
	if got := searchIDs(t, db, fine, QueryOptions{K: 1, ValidAt: 150}); !slices.Equal(got, []uint64{2}) {
		t.Errorf("nearest = %v, want [2]", got)
	}
}
