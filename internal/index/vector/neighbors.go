package vector

import (
	"github.com/chronodb-oss/chronodb/internal/index/vector/hnsw"
)

// NeighborhoodSubgraph returns the edges within maxHops graph links of startID, and the links
// between them weighted by distance.
func (t *TemporalVectorIndex) NeighborhoodSubgraph(startID uint64, maxHops int) (ids []uint64, links []hnsw.NeighborLink, err error) {
	t.mu.RLock()
	defer t.mu.RUnlock()
	if t.floatG != nil {
		return t.floatG.Neighborhood(startID, maxHops)
	}
	return t.graph.Neighborhood(startID, maxHops)
}
