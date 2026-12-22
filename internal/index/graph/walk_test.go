package graph

import (
	"context"
	"errors"
	"fmt"
	"testing"

	"github.com/chronodb-oss/chronodb/internal/core"
)

func TestWalk(t *testing.T) {
	s := testStore(t)
	// 1 -> 2 -> 3 -> 1, with 4 -> 2, a relation-9 shortcut 1 -> 3, and 2 -> 5 only until 100.
	for i, e := range []core.Edge{
		{Source: 1, Target: 2, Relation: 7},
		{Source: 2, Target: 3, Relation: 7},
		{Source: 3, Target: 1, Relation: 7},
		{Source: 4, Target: 2, Relation: 7},
		{Source: 1, Target: 3, Relation: 9},
		{Source: 2, Target: 5, Relation: 7, ValidTo: 100},
	} {
		e.ID, e.CommitT = uint64(i+1), 1
		if e.ValidTo == 0 {
			e.ValidTo = core.CurrentValidTo
		}
		if err := s.PutEdge(&e); err != nil {
			t.Fatal(err)
		}
	}
	for _, c := range []struct {
		name string
		o    WalkOptions
		want string // id@hop
	}{
		{"one hop", WalkOptions{Start: []uint64{1}, Depth: 1, ValidAt: 200}, "1@1 5@1"},
		{"cycle ends", WalkOptions{Start: []uint64{1}, Depth: 9, ValidAt: 200}, "1@1 5@1 2@2 3@2"},
		{"earlier", WalkOptions{Start: []uint64{1}, Depth: 2, ValidAt: 50}, "1@1 5@1 2@2 6@2 3@2"},
		{"relation", WalkOptions{Start: []uint64{1}, Depth: 2, ValidAt: 200, Relations: []uint16{9}}, "5@1"},
		{"relations", WalkOptions{Start: []uint64{1}, Depth: 1, ValidAt: 200, Relations: []uint16{9, 7, 9}}, "1@1 5@1"},
		{"incoming", WalkOptions{Start: []uint64{2}, Depth: 2, ValidAt: 200, Direction: Incoming}, "1@1 4@1 3@2"},
		{"both", WalkOptions{Start: []uint64{4}, Depth: 2, ValidAt: 200, Direction: Both}, "4@1 2@2 1@2"},
		{"repeated start", WalkOptions{Start: []uint64{4, 4}, Depth: 1, ValidAt: 200}, "4@1"},
		{"no depth", WalkOptions{Start: []uint64{1}, ValidAt: 200}, ""},
	} {
		got := ""
		err := NewEngine(s).Walk(context.Background(), c.o, func(e *core.Edge, hop int) (bool, error) {
			if got != "" {
				got += " "
			}
			got += fmt.Sprintf("%d@%d", e.ID, hop)
			return true, nil
		})
		if err != nil || got != c.want {
			t.Errorf("%s: got %q, %v; want %q", c.name, got, err, c.want)
		}
	}

	calls := 0
	all := WalkOptions{Start: []uint64{1}, Depth: 9, ValidAt: 200}
	if err := NewEngine(s).Walk(context.Background(), all, func(*core.Edge, int) (bool, error) {
		calls++
		return false, nil
	}); err != nil || calls != 1 {
		t.Errorf("stopped walk: %d calls, %v", calls, err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := NewEngine(s).Walk(ctx, all, func(*core.Edge, int) (bool, error) { return true, nil }); !errors.Is(err, context.Canceled) {
		t.Errorf("canceled walk: %v", err)
	}
}
