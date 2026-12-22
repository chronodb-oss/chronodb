package badger

import (
	"errors"
	"fmt"

	"github.com/chronodb-oss/chronodb/internal/core"
	bg "github.com/dgraph-io/badger/v4"
)

var keyVectorType = append(append([]byte(nil), PrefixMeta...), "vector_type"...)

// VectorType returns the name recorded by SetVectorType, or "" if there is none.
func (s *Store) VectorType() (string, error) {
	var name []byte
	err := s.db.View(func(txn *bg.Txn) error {
		item, err := txn.Get(keyVectorType)
		if errors.Is(err, bg.ErrKeyNotFound) {
			return nil
		}
		if err != nil {
			return err
		}
		name, err = item.ValueCopy(nil)
		return err
	})
	if err != nil {
		return "", fmt.Errorf("read vector type: %w", err)
	}
	return string(name), nil
}

// SetVectorType records which vector type this database uses.
func (s *Store) SetVectorType(name string) error {
	err := s.db.Update(func(txn *bg.Txn) error { return txn.Set(keyVectorType, []byte(name)) })
	if err != nil {
		return fmt.Errorf("write vector type: %w", err)
	}
	return nil
}

// StoredVectors reports whether any edge version, past ones included, holds an SQ8 vector and
// whether any holds a float32 one. It stops at the first SQ8 vector, so float is only complete
// when sq8 is false.
func (s *Store) StoredVectors() (sq8, float bool, err error) {
	errFound := errors.New("found an SQ8 vector")
	note := func(e *core.Edge) error {
		if e != nil {
			sq8 = sq8 || len(e.Vector) > 0
			float = float || len(e.VectorFloat) > 0
		}
		if sq8 {
			return errFound
		}
		return nil
	}
	err = s.ScanCurrent(note)
	if err == nil {
		err = s.ScanVersions(func(_ uint64, rows []VersionRow) error {
			for _, r := range rows {
				if err := note(r.Edge); err != nil {
					return err
				}
			}
			return nil
		})
	}
	if err != nil && !errors.Is(err, errFound) {
		return false, false, fmt.Errorf("scan stored vectors: %w", err)
	}
	return sq8, float, nil
}
