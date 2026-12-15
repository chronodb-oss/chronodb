package index

import (
	"errors"
	"math"

	"github.com/RoaringBitmap/roaring"
	"github.com/chronodb-oss/chronodb/internal/core"
	"github.com/chronodb-oss/chronodb/internal/index/attribute"
	"github.com/chronodb-oss/chronodb/internal/index/graph"
	"github.com/chronodb-oss/chronodb/internal/storage/badger"
)

// ErrPhase1IDOverflow is returned when the total number of edges in the system
// exceeds the uint32 range used by Roaring Bitmaps. This signals that the
// bitmap-backed secondary index cannot guarantee full recall and the system
// has outgrown Phase 1 limits.
var ErrPhase1IDOverflow = errors.New("index: total edge count exceeds uint32 — Phase 1 bitmap recall is incomplete")

// BruteForceQuery is a baseline ground-truth query: bitmap intersection first, then optional
// startNode incidence filter, then full edge materialization. Use for recall vs HNSW in Step 3.
//
// totalEdgeHint is an optional (>0) hint of the total number of edges in the store.
// If totalEdgeHint > math.MaxUint32, the function returns ErrPhase1IDOverflow immediately
// because the Roaring bitmap (uint32 keys) cannot represent all edge IDs.
func BruteForceQuery(
	bitmapIdx *attribute.BitmapIndex,
	store *badger.Store,
	filter map[uint32]string,
	startNode uint64,
	totalEdgeHint uint64,
) ([]*core.Edge, error) {
	if totalEdgeHint > math.MaxUint32 {
		return nil, ErrPhase1IDOverflow
	}

	var bm *roaring.Bitmap
	var err error
	if len(filter) > 0 {
		bm, err = bitmapIdx.Filter(filter)
		if err != nil {
			return nil, err
		}
	} else {
		return nil, attribute.ErrEmptyFilter
	}

	var out []*core.Edge
	it := bm.Iterator()
	for it.HasNext() {
		raw := it.Next()
		id := uint64(raw)
		e, err := store.GetEdge(id)
		if err != nil {
			continue
		}
		if startNode != 0 && !graph.IncidentTo(e, startNode) {
			continue
		}
		out = append(out, e)
	}
	return out, nil
}
