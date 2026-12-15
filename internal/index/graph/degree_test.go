package graph

import (
	"testing"

	"github.com/chronodb-oss/chronodb/internal/core"
)

// Badger recycles iterator items on Next, so reading an item after advancing returns
// another edge once a node has more neighbors than the prefetch window (100).
func TestHighDegreeNodeYieldsEachEdgeOnce(t *testing.T) {
	s := testStore(t)
	const n, hub = 500, 7
	for i := uint64(1); i <= n; i++ {
		for _, e := range []*core.Edge{
			{ID: i, Source: hub, Target: 1000 + i, ValidTo: core.CurrentValidTo},
			{ID: n + i, Source: 5000 + i, Target: hub, ValidTo: core.CurrentValidTo},
		} {
			if err := s.PutEdge(e); err != nil {
				t.Fatal(err)
			}
		}
	}
	g := NewEngine(s)
	for name, it := range map[string]EdgeIterator{
		"forward": g.ForwardIter(hub, 10, 0),
		"reverse": g.ReverseIter(hub, 10, 0),
	} {
		seen := map[uint64]int{}
		for it.Next() {
			seen[it.Edge().ID]++
		}
		if err := it.Err(); err != nil {
			t.Fatal(err)
		}
		if err := it.Close(); err != nil {
			t.Fatal(err)
		}
		dup := 0
		for _, c := range seen {
			dup += c - 1
		}
		if len(seen) != n || dup != 0 {
			t.Errorf("%s: %d distinct edges and %d duplicates, want %d and 0", name, len(seen), dup, n)
		}
	}
}
