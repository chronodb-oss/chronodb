package vector

import (
	"github.com/chronodb-oss/chronodb/internal/core"
	"github.com/chronodb-oss/chronodb/internal/storage/badger"
)

// Hydrate replays all edges from Badger (e: prefix) into the vector index.
// Edges without vectors are skipped. The store scan yields each edge key once;
// calling Hydrate again without clearing the index would re-invoke Add for every
// edge (HNSW replaces existing node keys).
func Hydrate(store *badger.Store, idx *TemporalVectorIndex) error {
	return store.StreamEdgesByPrefix(badger.PrefixEdge, 0, func(e *core.Edge) error {
		if len(e.Vector) == 0 && len(e.VectorFloat) == 0 {
			return nil
		}
		return idx.Add(e)
	})
}
