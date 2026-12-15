package graph

import (
	"github.com/chronodb-oss/chronodb/internal/core"
)

// BFS walks the graph up to maxDepth hops from startNode, collecting edges whose
// endpoints are reachable within that depth. Each hop only follows edges valid at validAt.
func (g *Engine) BFS(startNode uint64, maxDepth int, validAt int64) ([]*core.Edge, error) {
	if maxDepth < 1 {
		return nil, nil
	}

	var collected []*core.Edge
	visited := make(map[uint64]struct{})
	visited[startNode] = struct{}{}

	type qn struct {
		node uint64
		dep  int
	}
	queue := []qn{{startNode, 0}}

	for len(queue) > 0 {
		cur := queue[0]
		queue = queue[1:]
		if cur.dep >= maxDepth {
			continue
		}

		it := g.ForwardIter(cur.node, validAt, 0)
		for it.Next() {
			e := it.Edge()
			collected = append(collected, e)
			tgt := e.Target
			if cur.dep+1 >= maxDepth {
				continue
			}
			if _, ok := visited[tgt]; ok {
				continue
			}
			visited[tgt] = struct{}{}
			queue = append(queue, qn{tgt, cur.dep + 1})
		}
		if err := it.Err(); err != nil {
			_ = it.Close()
			return nil, err
		}
		if err := it.Close(); err != nil {
			return nil, err
		}
	}

	return collected, nil
}

// BFSNodes returns unique node IDs visited by BFS (including start) up to maxDepth.
func (g *Engine) BFSNodes(startNode uint64, maxDepth int, validAt int64) ([]uint64, error) {
	if maxDepth < 1 {
		return []uint64{startNode}, nil
	}

	var nodes []uint64
	seen := make(map[uint64]struct{})
	seen[startNode] = struct{}{}
	nodes = append(nodes, startNode)

	type qn struct {
		node uint64
		dep  int
	}
	queue := []qn{{startNode, 0}}

	for len(queue) > 0 {
		cur := queue[0]
		queue = queue[1:]
		if cur.dep >= maxDepth {
			continue
		}

		it := g.ForwardIter(cur.node, validAt, 0)
		for it.Next() {
			e := it.Edge()
			tgt := e.Target
			if cur.dep+1 >= maxDepth {
				continue
			}
			if _, ok := seen[tgt]; ok {
				continue
			}
			seen[tgt] = struct{}{}
			nodes = append(nodes, tgt)
			queue = append(queue, qn{tgt, cur.dep + 1})
		}
		if err := it.Err(); err != nil {
			_ = it.Close()
			return nil, err
		}
		if err := it.Close(); err != nil {
			return nil, err
		}
	}

	return nodes, nil
}

// IncidentTo returns true if node is Source or Target of the edge.
func IncidentTo(e *core.Edge, node uint64) bool {
	return e.Source == node || e.Target == node
}
