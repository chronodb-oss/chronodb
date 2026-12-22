package engine

import (
	"errors"
	"fmt"

	"github.com/chronodb-oss/chronodb/internal/index/vector"
	"github.com/chronodb-oss/chronodb/internal/storage/badger"
)

// ErrVectorType is returned when a database is opened with a vector type that its stored
// vectors do not have.
var ErrVectorType = errors.New("database holds vectors of another type")

// resolveVectorType returns the vector type to open the store with and records it there. want
// is the type the caller asked for, or nil to keep the one the database already uses (SQ8 if
// it is new). A database that holds vectors never changes type: SQ8 has lost the detail that
// float32 needs, and the reverse would discard it.
func resolveVectorType(store *badger.Store, want *vector.IndexType) (vector.IndexType, error) {
	name, err := store.VectorType()
	if err != nil {
		return 0, err
	}
	recorded := vector.HNSW_SQ8
	if name != "" {
		if recorded, err = vector.ParseIndexType(name); err != nil {
			return 0, err
		}
		if want == nil || *want == recorded {
			return recorded, nil
		}
	}
	// The type was never recorded (older databases), or the caller wants to change it.
	sq8, float, err := store.StoredVectors()
	if err != nil {
		return 0, err
	}
	if name == "" && float && !sq8 {
		recorded = vector.HNSW_FLAT
	}
	typ := recorded
	if want != nil {
		typ = *want
	}
	if typ != recorded && (sq8 || float) {
		return 0, fmt.Errorf("%w: it uses %s, not %s; to change it, load the original vectors into a new database",
			ErrVectorType, recorded, typ)
	}
	return typ, store.SetVectorType(typ.String())
}
