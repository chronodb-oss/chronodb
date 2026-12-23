package vector

import (
	"bytes"
	"testing"

	"github.com/chronodb-oss/chronodb/internal/core"
)

func TestTemporalSnapshotRoundTrip(t *testing.T) {
	tv := NewTemporalVectorIndex()
	e1 := &core.Edge{
		ID: 1, Source: 1, Target: 2, Relation: 0,
		Vector:  []int8{10, 20, 30, 40},
		CommitT: 100, ValidFrom: 0, ValidTo: core.CurrentValidTo,
	}
	if err := tv.Add(e1); err != nil {
		t.Fatal(err)
	}
	var buf bytes.Buffer
	if err := tv.ExportSnapshot(&buf); err != nil {
		t.Fatal(err)
	}
	tv2 := NewTemporalVectorIndex()
	if err := tv2.ImportSnapshot(&buf); err != nil {
		t.Fatal(err)
	}
	res, err := tv2.Search([]float32{0.1, 0.2, 0.3, 0.4}, 5, NoTemporalFilter, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(res) < 1 || res[0].ID != 1 {
		t.Fatalf("search %+v", res)
	}
}

// The setting belongs to the configuration, so a graph read from a snapshot keeps it too.
func TestNoGroupsSurvivesImport(t *testing.T) {
	for _, typ := range []IndexType{HNSW_SQ8, HNSW_FLAT} {
		cfg := DefaultConfig()
		cfg.Type, cfg.NoGroups = typ, true
		tv := NewTemporalVectorIndexFromConfig(cfg)
		add := func(id uint64) {
			t.Helper()
			e := &core.Edge{ID: id, CommitT: int64(id), ValidTo: core.CurrentValidTo}
			tv.SetVector(e, []float32{0.1, 0.2, 0.3, 0.4})
			if err := tv.Add(e); err != nil {
				t.Fatal(err)
			}
		}
		nodes := func() int {
			if typ == HNSW_FLAT {
				return tv.FloatGraph().Nodes()
			}
			return tv.Graph().Nodes()
		}
		add(1)
		add(2)
		var buf bytes.Buffer
		if err := tv.ExportSnapshot(&buf); err != nil {
			t.Fatal(err)
		}
		if err := tv.ImportSnapshot(&buf); err != nil {
			t.Fatal(err)
		}
		add(3)
		if n := nodes(); n != 3 {
			t.Errorf("%s: 3 copies use %d nodes, want 3", typ, n)
		}
	}
}
