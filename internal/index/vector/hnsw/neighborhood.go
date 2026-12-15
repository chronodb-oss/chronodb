package hnsw

import (
	"errors"
	"sort"
)

// ErrNeighborNotIndexed is returned when the start node is not present in the base layer.
var ErrNeighborNotIndexed = errors.New("hnsw: id not in base layer graph")

// NeighborLink is one undirected HNSW layer-0 edge between two indexed nodes.
type NeighborLink struct {
	Src, Tgt uint64
	Weight   float32
}

// FloatNeighborhood returns all nodes within maxHops graph hops of start (inclusive) on the
// base layer, and all layer-0 edges between those nodes with Distance as weight.
func FloatNeighborhood(g *FloatGraph, start uint64, maxHops int) (ids []uint64, links []NeighborLink, err error) {
	if g == nil || len(g.layers) == 0 {
		return nil, nil, ErrNeighborNotIndexed
	}
	if _, ok := g.layers[0].nodes[start]; !ok {
		return nil, nil, ErrNeighborNotIndexed
	}
	if maxHops < 0 {
		maxHops = 0
	}
	if g.Distance == nil {
		return nil, nil, errors.New("hnsw: FloatGraph.Distance must be set")
	}

	dist := map[uint64]int{start: 0}
	q := []uint64{start}
	for head := 0; head < len(q); head++ {
		u := q[head]
		if dist[u] == maxHops {
			continue
		}
		uNode := g.layers[0].nodes[u]
		if uNode == nil {
			continue
		}
		for _, ref := range uNode.neighbors {
			v := ref.key
			if _, seen := dist[v]; seen {
				continue
			}
			dist[v] = dist[u] + 1
			q = append(q, v)
		}
	}

	ids = make([]uint64, 0, len(dist))
	for id := range dist {
		ids = append(ids, id)
	}
	sort.Slice(ids, func(i, j int) bool { return ids[i] < ids[j] })

	links = make([]NeighborLink, 0)
	for _, u := range ids {
		if uNode := g.layers[0].nodes[u]; uNode != nil {
			vu, ok := g.Lookup(u)
			if !ok {
				continue
			}
			for _, ref := range uNode.neighbors {
				v := ref.key
				if _, in := dist[v]; !in || u >= v {
					continue
				}
				vv, ok2 := g.Lookup(v)
				if !ok2 {
					continue
				}
				links = append(links, NeighborLink{Src: u, Tgt: v, Weight: g.Distance(vu, vv)})
			}
		}
	}
	return ids, links, nil
}

// SQ8Neighborhood is like FloatNeighborhood for SQ8 graphs.
func SQ8Neighborhood(g *Graph, start uint64, maxHops int) (ids []uint64, links []NeighborLink, err error) {
	if g == nil || len(g.layers) == 0 {
		return nil, nil, ErrNeighborNotIndexed
	}
	if _, ok := g.layers[0].nodes[start]; !ok {
		return nil, nil, ErrNeighborNotIndexed
	}
	if maxHops < 0 {
		maxHops = 0
	}
	if g.Distance == nil {
		return nil, nil, errors.New("hnsw: Graph.Distance must be set")
	}

	dist := map[uint64]int{start: 0}
	q := []uint64{start}
	for head := 0; head < len(q); head++ {
		u := q[head]
		if dist[u] == maxHops {
			continue
		}
		uNode := g.layers[0].nodes[u]
		if uNode == nil {
			continue
		}
		for _, ref := range uNode.neighbors {
			v := ref.key
			if _, seen := dist[v]; seen {
				continue
			}
			dist[v] = dist[u] + 1
			q = append(q, v)
		}
	}

	ids = make([]uint64, 0, len(dist))
	for id := range dist {
		ids = append(ids, id)
	}
	sort.Slice(ids, func(i, j int) bool { return ids[i] < ids[j] })

	links = make([]NeighborLink, 0)
	for _, u := range ids {
		if uNode := g.layers[0].nodes[u]; uNode != nil {
			vu, ok := g.Lookup(u)
			if !ok {
				continue
			}
			for _, ref := range uNode.neighbors {
				v := ref.key
				if _, in := dist[v]; !in || u >= v {
					continue
				}
				vv, ok2 := g.Lookup(v)
				if !ok2 {
					continue
				}
				links = append(links, NeighborLink{Src: u, Tgt: v, Weight: g.Distance(vu, vv)})
			}
		}
	}
	return ids, links, nil
}
