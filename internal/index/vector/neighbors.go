package vector

import (
	"github.com/chronodb-oss/chronodb/internal/index/vector/hnsw"
)

// NeighborhoodSubgraph walks the HNSW base layer up to maxHops from startID and returns
// the induced subgraph (nodes and undirected links with metric distance as weight).
func (t *TemporalVectorIndex) NeighborhoodSubgraph(startID uint64, maxHops int) (ids []uint64, links []hnsw.NeighborLink, err error) {
	t.mu.RLock()
	defer t.mu.RUnlock()
	if t.floatG != nil {
		return hnsw.FloatNeighborhood(t.floatG, startID, maxHops)
	}
	if t.graph != nil {
		return hnsw.SQ8Neighborhood(t.graph, startID, maxHops)
	}
	return nil, nil, hnsw.ErrNeighborNotIndexed
}
