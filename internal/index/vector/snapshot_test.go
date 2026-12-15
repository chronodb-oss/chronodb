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
	last, err := tv2.ImportSnapshot(&buf)
	if err != nil {
		t.Fatal(err)
	}
	if last != 100 {
		t.Fatalf("lastCommit %d", last)
	}
	if tv2.MaxCommitT() != 100 {
		t.Fatalf("MaxCommitT %d", tv2.MaxCommitT())
	}
	res, err := tv2.Search([]float32{0.1, 0.2, 0.3, 0.4}, 5, NoTemporalFilter, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(res) < 1 || res[0].ID != 1 {
		t.Fatalf("search %+v", res)
	}
}
