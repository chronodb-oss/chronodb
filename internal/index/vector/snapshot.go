package vector

import (
	"fmt"
	"io"

	"github.com/chronodb-oss/chronodb/internal/index/vector/hnsw"
)

// ExportSnapshot writes the graph of current vectors to w. Validity, tags, and history are not
// included; they are reloaded from the store.
func (t *TemporalVectorIndex) ExportSnapshot(w io.Writer) error {
	t.mu.RLock()
	defer t.mu.RUnlock()
	if t.floatG != nil {
		return t.floatG.WriteSnapshot(w)
	}
	return t.graph.WriteSnapshot(w)
}

// ImportSnapshot replaces this index with the graph in r. The snapshot decides metric and M,
// unless it is empty; search and construction beam widths stay as configured. A snapshot of
// another vector type is refused with hnsw.ErrSnapshotFormat.
//
// A snapshot only saves rebuilding the graph. It carries no validity and may predate updates
// and deletes, so callers must apply every current edge, then Retain, before serving searches.
func (t *TemporalVectorIndex) ImportSnapshot(r io.Reader) error {
	g, fg, err := hnsw.ReadSnapshot(r)
	if err != nil {
		return err
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	next := NewTemporalVectorIndexFromConfig(t.cfg)
	switch {
	case g != nil && g.Len() > 0:
		if t.floatG != nil {
			return wrongType(HNSW_SQ8, HNSW_FLAT)
		}
		setParams(g, t.cfg)
		next.graph = g
		next.meta = make([]edgeMeta, g.Slots())
	case fg != nil && fg.Len() > 0:
		if t.floatG == nil {
			return wrongType(HNSW_FLAT, HNSW_SQ8)
		}
		setParams(fg, t.cfg)
		next.floatG = fg
		next.meta = make([]edgeMeta, fg.Slots())
	}
	t.graph, t.floatG, t.meta = next.graph, next.floatG, next.meta
	t.past, t.detached = next.past, next.detached
	return nil
}

func wrongType(got, want IndexType) error {
	return fmt.Errorf("%w: it holds %s vectors but the index is %s", hnsw.ErrSnapshotFormat, got, want)
}
