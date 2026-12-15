package engine

import (
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/chronodb-oss/chronodb/internal/index/vector"
)

func TestExportVectorSnapshot(t *testing.T) {
	dir := t.TempDir()
	db, err := OpenWithConfig(dir, vector.DefaultConfig())
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := db.Close(); err != nil {
			t.Errorf("close db: %v", err)
		}
	}()

	out := filepath.Join(t.TempDir(), "export.snap")
	id, size, err := db.ExportVectorSnapshot(out)
	if err != nil {
		t.Fatal(err)
	}
	if len(id) != 32 {
		t.Fatalf("expected 32-char hex snapshot id, got %q len=%d", id, len(id))
	}
	st, err := os.Stat(out)
	if err != nil {
		t.Fatal(err)
	}
	if uint64(st.Size()) != size {
		t.Fatalf("size mismatch: stat=%d returned=%d", st.Size(), size)
	}
}

func TestExportVectorSnapshotEmptyPath(t *testing.T) {
	dir := t.TempDir()
	db, err := OpenWithConfig(dir, vector.DefaultConfig())
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := db.Close(); err != nil {
			t.Errorf("close db: %v", err)
		}
	}()

	_, _, err = db.ExportVectorSnapshot("")
	if !errors.Is(err, ErrExportDestinationEmpty) {
		t.Fatalf("want ErrExportDestinationEmpty, got %v", err)
	}
}
