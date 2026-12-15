package memory

import (
	"fmt"

	"github.com/chronodb-oss/chronodb/internal/core"
	"github.com/chronodb-oss/chronodb/internal/engine"
	"github.com/chronodb-oss/chronodb/internal/index/vector"
)

// Memory is the high-level SDK over engine.DB + an Embedder.
type Memory struct {
	db       *engine.DB
	embedder Embedder
}

// New constructs a Memory facade.
func New(db *engine.DB, embedder Embedder) *Memory {
	return &Memory{db: db, embedder: embedder}
}

// DB exposes the underlying database handle.
func (m *Memory) DB() *engine.DB { return m.db }

// AttributeFilter converts string key -> value pairs into bitmap filter key IDs (InternKey per key).
func AttributeFilter(mdb *engine.DB, attrs map[string]string) (map[uint32]string, error) {
	if len(attrs) == 0 {
		return nil, nil
	}
	reg := mdb.Registry()
	out := make(map[uint32]string, len(attrs))
	for k, v := range attrs {
		kid, err := reg.InternKey(k)
		if err != nil {
			return nil, err
		}
		out[kid] = v
	}
	return out, nil
}

// Store embeds text, quantizes to SQ8, interns attributes as tags, and writes a VVE edge.
func (m *Memory) Store(text string, source, target uint64, relation uint16, attrs map[string]string) (uint64, error) {
	vec, err := m.embedder.Embed(text)
	if err != nil {
		return 0, err
	}
	qv := vector.QuantizeSQ8(vec)

	var attrIDs []uint32
	reg := m.db.Registry()
	for k, v := range attrs {
		tid, err := reg.InternTag(k, v)
		if err != nil {
			return 0, err
		}
		attrIDs = append(attrIDs, tid)
	}

	commitT := core.NowCommitTime()
	id := m.db.NextEdgeID()
	if id == 0 {
		return 0, fmt.Errorf("edge id space exhausted")
	}
	e := &core.Edge{
		ID:        id,
		Source:    source,
		Target:    target,
		Relation:  relation,
		Vector:    qv,
		CommitT:   commitT,
		ValidFrom: core.NowValidTime(),
		ValidTo:   core.CurrentValidTo,
		AttrIDs:   attrIDs,
		Payload:   []byte(text),
	}
	if err := m.db.Executor().AddEdge(e); err != nil {
		return 0, err
	}
	return id, nil
}

// Recall embeds the query text and runs the fused executor search.
func (m *Memory) Recall(text string, opts engine.QueryOptions) (*engine.QueryResult, error) {
	vec, err := m.embedder.Embed(text)
	if err != nil {
		return nil, err
	}
	return m.db.Executor().ExecuteSearch(vec, opts)
}
