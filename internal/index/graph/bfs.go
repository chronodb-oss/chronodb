package graph

import (
	"context"

	"github.com/chronodb-oss/chronodb/internal/core"
)

// Direction says which way a walk follows edges.
type Direction int

const (
	Outgoing Direction = iota // from source to target
	Incoming                  // from target to source
	Both
)

// WalkOptions describes a breadth-first walk.
type WalkOptions struct {
	Start     []uint64
	Depth     int      // hops to follow
	ValidAt   int64    // Unix seconds; NoTemporalFilter follows every edge
	Relations []uint16 // follow only these; empty means all
	Direction Direction
}

// Walk follows edges breadth first from the start nodes and calls fn once for each, with its
// distance in hops: 1 for the edges at a start node. The walk ends early when fn returns false
// or an error, or when ctx is done. All of it reads one consistent state of the store.
func (g *Engine) Walk(ctx context.Context, o WalkOptions, fn func(e *core.Edge, hop int) (bool, error)) error {
	txn := g.store.DB().NewTransaction(false)
	defer txn.Discard()

	visited := make(map[uint64]struct{}, len(o.Start))
	var level, next []uint64
	visit := func(node uint64) {
		if _, ok := visited[node]; !ok {
			visited[node] = struct{}{}
			next = append(next, node)
		}
	}
	for _, n := range o.Start {
		visit(n)
	}
	// Going one way, an edge is only met at its near end. Going both ways, it is met twice.
	var seen map[uint64]struct{}
	if o.Direction == Both {
		seen = make(map[uint64]struct{})
	}
	for hop := 1; hop <= o.Depth && len(next) > 0; hop++ {
		level, next = next, nil
		for _, node := range level {
			if err := ctx.Err(); err != nil {
				return err
			}
			for _, reverse := range []bool{false, true} {
				if reverse && o.Direction == Outgoing || !reverse && o.Direction == Incoming {
					continue
				}
				it := newAdjacencyIter(g.store, node, reverse, o.ValidAt, g.asOf, o.Relations...)
				it.txn, it.borrowed, it.ctx = txn, true, ctx
				more := true
				for more && it.Next() {
					e := it.Edge()
					if seen != nil {
						if _, dup := seen[e.ID]; dup {
							continue
						}
						seen[e.ID] = struct{}{}
					}
					var err error
					if more, err = fn(e, hop); err != nil {
						_ = it.Close()
						return err
					}
					if reverse {
						visit(e.Source)
					} else {
						visit(e.Target)
					}
				}
				err := it.Err()
				_ = it.Close()
				if err != nil || !more {
					return err
				}
			}
		}
	}
	return nil
}

// BFS returns the edges within maxDepth outgoing hops of startNode that are valid at validAt.
func (g *Engine) BFS(startNode uint64, maxDepth int, validAt int64) ([]*core.Edge, error) {
	var out []*core.Edge
	err := g.Walk(context.Background(), WalkOptions{Start: []uint64{startNode}, Depth: maxDepth, ValidAt: validAt},
		func(e *core.Edge, _ int) (bool, error) {
			out = append(out, e)
			return true, nil
		})
	return out, err
}

// IncidentTo returns true if node is Source or Target of the edge.
func IncidentTo(e *core.Edge, node uint64) bool {
	return e.Source == node || e.Target == node
}
