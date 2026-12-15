package hnsw

import (
	"cmp"
	"errors"
	"slices"
)

// ErrNeighborNotIndexed is returned when the start key is not in the index.
var ErrNeighborNotIndexed = errors.New("hnsw: id not in base layer graph")

// NeighborLink is one undirected link between two keys.
type NeighborLink struct {
	Src, Tgt uint64
	Weight   float32
}

// Neighborhood returns the keys within maxHops links of start, inclusive, and the links between
// them with their distance as weight. Near-duplicates that share a graph node count as linked
// to it. Deleted nodes are never returned, but paths through them still count.
func (g *Index[T]) Neighborhood(start uint64, maxHops int) (ids []uint64, links []NeighborLink, err error) {
	from, ok := g.slots[start]
	if !ok {
		return nil, nil, ErrNeighborNotIndexed
	}
	adjacent := func(s uint32) []uint32 {
		if g.state[s]&stateChild != 0 {
			return []uint32{g.parent[s]}
		}
		if gr := g.groups[s]; gr != nil {
			return slices.Concat(g.links(s, 0), gr.members)
		}
		return g.links(s, 0)
	}
	hops := map[uint32]int{from: 0}
	queue := []uint32{from}
	for i := 0; i < len(queue); i++ {
		s := queue[i]
		if hops[s] >= maxHops {
			continue
		}
		for _, x := range adjacent(s) {
			if _, seen := hops[x]; !seen {
				hops[x] = hops[s] + 1
				queue = append(queue, x)
			}
		}
	}

	type pair struct{ a, b uint64 }
	seen := map[pair]struct{}{}
	for _, s := range queue {
		if g.state[s]&stateLive == 0 {
			continue
		}
		ids = append(ids, g.keys[s])
		for _, x := range adjacent(s) {
			if _, in := hops[x]; !in || g.state[x]&stateLive == 0 {
				continue
			}
			p := pair{min(g.keys[s], g.keys[x]), max(g.keys[s], g.keys[x])}
			if _, dup := seen[p]; dup {
				continue
			}
			seen[p] = struct{}{}
			links = append(links, NeighborLink{Src: p.a, Tgt: p.b, Weight: g.space.metric.reported(g.between(s, x))})
		}
	}
	slices.Sort(ids)
	slices.SortFunc(links, func(a, b NeighborLink) int {
		return cmp.Or(cmp.Compare(a.Src, b.Src), cmp.Compare(a.Tgt, b.Tgt))
	})
	return ids, links, nil
}
