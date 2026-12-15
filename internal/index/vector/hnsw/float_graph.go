package hnsw

import (
	"fmt"
	"math/rand"
	"slices"
)

// FloatNode is a point with a raw float32 vector (no SQ8).
type FloatNode struct {
	Key   uint64
	Value []float32
}

// MakeFloatNode constructs a float node.
func MakeFloatNode(key uint64, vec []float32) FloatNode {
	return FloatNode{Key: key, Value: vec}
}

// floatNeighborRef is one undirected edge in a layer, sorted by key in the slice.
type floatNeighborRef struct {
	key  uint64
	node *floatLayerNode
}

func floatNeighborSearch(s []floatNeighborRef, key uint64) (int, bool) {
	return slices.BinarySearchFunc(s, key, func(r floatNeighborRef, k uint64) int {
		if r.key < k {
			return -1
		}
		if r.key > k {
			return 1
		}
		return 0
	})
}

func floatNeighborUpsert(s []floatNeighborRef, key uint64, node *floatLayerNode) []floatNeighborRef {
	i, found := floatNeighborSearch(s, key)
	if found {
		s[i].node = node
		return s
	}
	var zero floatNeighborRef
	s = append(s, zero)
	copy(s[i+1:], s[i:])
	s[i] = floatNeighborRef{key: key, node: node}
	return s
}

func floatNeighborRemove(s []floatNeighborRef, key uint64) []floatNeighborRef {
	i, found := floatNeighborSearch(s, key)
	if !found {
		return s
	}
	return slices.Delete(s, i, i+1)
}

func floatNeighborHas(s []floatNeighborRef, key uint64) bool {
	_, ok := floatNeighborSearch(s, key)
	return ok
}

func floatNodePtrSliceContains(nodes []*floatLayerNode, x *floatLayerNode) bool {
	for _, n := range nodes {
		if n.Key == x.Key {
			return true
		}
	}
	return false
}

type floatLayerNode struct {
	FloatNode
	neighbors []floatNeighborRef // sorted by key, len <= M after pruning
}

// addNeighbor adds a bidirectional link and prunes using the HNSW diverse-neighbor heuristic (Sec. 4.2).
func (n *floatLayerNode) addNeighbor(newNode *floatLayerNode, m int, dist FloatDistanceFunc) {
	n.neighbors = floatNeighborUpsert(n.neighbors, newNode.Key, newNode)
	if len(n.neighbors) <= m {
		return
	}

	cands := borrowFloatPruneCand(len(n.neighbors))
	for _, nb := range n.neighbors {
		cands = append(cands, floatPruneCand{node: nb.node, d: dist(nb.node.Value, n.Value)})
	}
	slices.SortFunc(cands, func(a, b floatPruneCand) int {
		if a.d < b.d {
			return -1
		}
		if a.d > b.d {
			return 1
		}
		return 0
	})

	selected := make([]*floatLayerNode, 0, m)
	for _, c := range cands {
		if len(selected) >= m {
			break
		}
		keep := true
		for _, s := range selected {
			if dist(c.node.Value, s.Value) < c.d {
				keep = false
				break
			}
		}
		if keep {
			selected = append(selected, c.node)
		}
	}
	for _, c := range cands {
		if len(selected) >= m {
			break
		}
		if !floatNodePtrSliceContains(selected, c.node) {
			selected = append(selected, c.node)
		}
	}
	releaseFloatPruneCand(cands)

	newNeighbors := make([]floatNeighborRef, 0, len(selected))
	for _, node := range selected {
		newNeighbors = append(newNeighbors, floatNeighborRef{key: node.Key, node: node})
	}
	slices.SortFunc(newNeighbors, func(a, b floatNeighborRef) int {
		if a.key < b.key {
			return -1
		}
		if a.key > b.key {
			return 1
		}
		return 0
	})

	kept := make(map[uint64]struct{}, len(newNeighbors))
	for _, r := range newNeighbors {
		kept[r.key] = struct{}{}
	}

	old := n.neighbors
	for _, ref := range old {
		if _, ok := kept[ref.key]; !ok {
			ref.node.neighbors = floatNeighborRemove(ref.node.neighbors, n.Key)
			ref.node.replenish(m, dist)
		}
	}
	n.neighbors = newNeighbors
}

type floatSearchCandidate struct {
	node *floatLayerNode
	dist float32
}

func (s floatSearchCandidate) Less(o floatSearchCandidate) bool { return s.dist < o.dist }

func cmpFloatSearchCandAsc(a, target floatSearchCandidate) int {
	if a.dist < target.dist {
		return -1
	}
	if a.dist > target.dist {
		return 1
	}
	return 0
}

func insertFloatSearchCandSorted(result []floatSearchCandidate, c floatSearchCandidate, cap int) []floatSearchCandidate {
	idx, _ := slices.BinarySearchFunc(result, c, cmpFloatSearchCandAsc)
	if len(result) < cap {
		result = append(result, floatSearchCandidate{})
		copy(result[idx+1:], result[idx:])
		result[idx] = c
		return result
	}
	if idx >= len(result) {
		return result
	}
	copy(result[idx+1:], result[idx:len(result)-1])
	result[idx] = c
	return result
}

// search runs greedy search. Caller must call ReleaseFloatSearchCandidates on the returned slice when done.
func (n *floatLayerNode) search(k, efSearch int, target []float32, distance FloatDistanceFunc, filter func(uint64) bool, g *FloatGraph, lay *floatLayer) []floatSearchCandidate {
	efBuf := efSearch
	if k > efBuf {
		efBuf = k
	}

	visited := make(map[uint64]struct{}, efSearch*4)

	heapData := borrowFloatSearchCand(efSearch)
	candidates := Heap[floatSearchCandidate]{}
	candidates.Init(heapData)
	entryDist := distance(n.Value, target)
	candidates.Push(floatSearchCandidate{node: n, dist: entryDist})

	result := borrowFloatSearchCand(efBuf)

	if filter == nil || filter(n.Key) {
		result = insertFloatSearchCandSorted(result, floatSearchCandidate{node: n, dist: entryDist}, efBuf)
	}
	visited[n.Key] = struct{}{}

	for candidates.Len() > 0 {
		current := candidates.Pop()
		if len(result) >= efBuf && len(result) > 0 && current.dist > result[len(result)-1].dist {
			break
		}

		cur := current.node
		for _, nb := range cur.neighbors {
			neighborID := nb.key
			if _, ok := visited[neighborID]; ok {
				continue
			}
			visited[neighborID] = struct{}{}
			var neighbor *floatLayerNode
			if lay != nil {
				neighbor = lay.nodes[neighborID]
			}
			if neighbor == nil {
				continue
			}

			dist := distance(neighbor.Value, target)
			cand := floatSearchCandidate{node: neighbor, dist: dist}

			if filter == nil || filter(neighborID) {
				if len(result) < efBuf {
					result = insertFloatSearchCandSorted(result, cand, efBuf)
				} else if dist < result[len(result)-1].dist {
					result = insertFloatSearchCandSorted(result, cand, efBuf)
				}
			}

			candidates.Push(floatSearchCandidate{node: neighbor, dist: dist})
			if candidates.Len() > efSearch {
				candidates.PopLast()
			}
		}
	}

	releaseFloatSearchCand(candidates.Slice())

	out := result
	if len(out) > k {
		out = out[:k]
	}
	return out
}

func (n *floatLayerNode) replenish(m int, dist FloatDistanceFunc) {
	if len(n.neighbors) >= m {
		return
	}
	for _, nbRef := range n.neighbors {
		neighbor := nbRef.node
		for _, candRef := range neighbor.neighbors {
			if candRef.node == n {
				continue
			}
			if floatNeighborHas(n.neighbors, candRef.key) {
				continue
			}
			n.addNeighbor(candRef.node, m, dist)
			if len(n.neighbors) >= m {
				return
			}
		}
	}
}

func (n *floatLayerNode) isolate(m int, dist FloatDistanceFunc) {
	for _, ref := range n.neighbors {
		ref.node.neighbors = floatNeighborRemove(ref.node.neighbors, n.Key)
	}
	for _, ref := range n.neighbors {
		ref.node.replenish(m, dist)
	}
}

type floatLayer struct {
	nodes map[uint64]*floatLayerNode
}

func (l *floatLayer) entry() *floatLayerNode {
	if l == nil {
		return nil
	}
	for _, node := range l.nodes {
		return node
	}
	return nil
}

func (l *floatLayer) size() int {
	if l == nil {
		return 0
	}
	return len(l.nodes)
}

func (g *FloatGraph) resolveSearchPoint(lay *floatLayer, elevator *uint64) *floatLayerNode {
	if lay == nil {
		return nil
	}
	if elevator != nil {
		if n, ok := lay.nodes[*elevator]; ok && n != nil {
			return n
		}
	}
	return lay.entry()
}

// FloatDistanceFunc compares two float32 vectors. Smaller is closer.
type FloatDistanceFunc func(a, b []float32) float32

// FloatGraph is an HNSW index over uint64 keys and float32 vectors (e.g. raw L2).
// Callers (e.g. TemporalVectorIndex) must serialize mutating calls if used concurrently.
type FloatGraph struct {
	Distance       FloatDistanceFunc
	Metric         DistanceMetric
	Rng            *rand.Rand
	M              int
	Ml             float64
	EfSearch       int
	EfConstruction int // beam width during Add; 0 means use EfSearch
	layers         []*floatLayer
}

// ReleaseFloatSearchCandidates returns search buffers from floatLayerNode.search to the pool.
func ReleaseFloatSearchCandidates(s []floatSearchCandidate) {
	if len(s) == 0 {
		return
	}
	releaseFloatSearchCand(s[:cap(s)])
}

// NewFloatGraph returns defaults for float32 L2 (M=16, Euclidean).
func NewFloatGraph() *FloatGraph {
	return &FloatGraph{
		M:              16,
		Ml:             0.25,
		Distance:       EuclideanFloat32,
		Metric:         MetricL2,
		EfSearch:       64,
		EfConstruction: 200,
		Rng:            defaultRand(),
	}
}

func (g *FloatGraph) efConstruction() int {
	if g.EfConstruction > 0 {
		return g.EfConstruction
	}
	return g.EfSearch
}

func (g *FloatGraph) randomLevel() int {
	max := 1
	if len(g.layers) > 0 {
		if g.Ml == 0 {
			panic("hnsw: Ml must be > 0")
		}
		max = maxLevel(g.Ml, g.layers[0].size())
	}
	for level := 0; level < max; level++ {
		if g.Rng == nil {
			g.Rng = defaultRand()
		}
		if g.Rng.Float64() > g.Ml {
			return level
		}
	}
	return max
}

func (g *FloatGraph) assertDims(n []float32) {
	if len(g.layers) == 0 {
		return
	}
	if d := g.Dims(); d != len(n) {
		panic(fmt.Sprint("hnsw: float dimension mismatch: ", d, " != ", len(n)))
	}
}

// Dims returns vector dimensionality or 0 if empty.
func (g *FloatGraph) Dims() int {
	if len(g.layers) == 0 {
		return 0
	}
	return len(g.layers[0].entry().Value)
}

// Add inserts or replaces a node.
func (g *FloatGraph) Add(nodes ...FloatNode) {
	for _, node := range nodes {
		key := node.Key
		vec := node.Value
		g.assertDims(vec)
		insertLevel := g.randomLevel()
		for insertLevel >= len(g.layers) {
			g.layers = append(g.layers, &floatLayer{})
		}
		var elevator *uint64
		preLen := g.Len()
		mCap := g.M

		for i := len(g.layers) - 1; i >= 0; i-- {
			layer := g.layers[i]
			newNode := &floatLayerNode{
				FloatNode: FloatNode{Key: key, Value: vec},
				neighbors: make([]floatNeighborRef, 0, mCap),
			}

			// Handle empty layer initialization
			if layer.entry() == nil {
				if layer.nodes == nil {
					layer.nodes = make(map[uint64]*floatLayerNode, 1024)
				}
				layer.nodes[key] = newNode
				continue
			}

			searchPoint := g.resolveSearchPoint(layer, elevator)
			if searchPoint == nil {
				if layer.nodes == nil {
					layer.nodes = make(map[uint64]*floatLayerNode, 1024)
				}
				layer.nodes[key] = newNode
				continue
			}
			if g.Distance == nil {
				panic("hnsw: FloatGraph.Distance must be set")
			}

			if i > insertLevel {
				neighborhood := searchPoint.search(1, 1, vec, g.Distance, nil, g, layer)
				if len(neighborhood) == 0 {
					elevator = nil
					continue
				}
				elevator = ptr(neighborhood[0].node.Key)
				ReleaseFloatSearchCandidates(neighborhood)
			} else {
				neighborhood := searchPoint.search(g.efConstruction(), g.efConstruction(), vec, g.Distance, nil, g, layer)
				if len(neighborhood) == 0 {
					panic("hnsw: empty neighborhood during float insert")
				}

				slices.SortFunc(neighborhood, func(a, b floatSearchCandidate) int {
					if a.dist < b.dist {
						return -1
					}
					if a.dist > b.dist {
						return 1
					}
					return 0
				})

				elevator = ptr(neighborhood[0].node.Key)

				if _, ok := layer.nodes[key]; ok {
					g.Delete(key)
				}
				if layer.nodes == nil {
					layer.nodes = make(map[uint64]*floatLayerNode, 1024)
				}
				layer.nodes[key] = newNode

				limit := g.M
				if len(neighborhood) < limit {
					limit = len(neighborhood)
				}
				for j := 0; j < limit; j++ {
					nb := neighborhood[j]
					nb.node.addNeighbor(newNode, g.M, g.Distance)
					newNode.addNeighbor(nb.node, g.M, g.Distance)
				}
				ReleaseFloatSearchCandidates(neighborhood)
			}
		}

		if g.Len() != preLen+1 {
			if len(g.layers) > 0 && g.layers[len(g.layers)-1].entry() == nil {
				g.layers = g.layers[:len(g.layers)-1]
			}
		}
	}
}

// FloatSearchResult is one float neighbor with distance.
type FloatSearchResult struct {
	FloatNode
	Distance float32
}

// SearchFiltered runs k-NN with optional predicate.
func (g *FloatGraph) SearchFiltered(near []float32, k int, filter func(uint64) bool) []FloatSearchResult {
	g.assertDims(near)
	if len(g.layers) == 0 {
		return nil
	}

	efSearch := g.EfSearch
	var elevator *uint64

	for layer := len(g.layers) - 1; layer >= 0; layer-- {
		lay := g.layers[layer]
		searchPoint := g.resolveSearchPoint(lay, elevator)
		if searchPoint == nil {
			return nil
		}
		if layer > 0 {
			nodes := searchPoint.search(1, efSearch, near, g.Distance, nil, g, lay)
			if len(nodes) == 0 {
				elevator = nil
				continue
			}
			elevator = ptr(nodes[0].node.Key)
			ReleaseFloatSearchCandidates(nodes)
			continue
		}
		nodes := searchPoint.search(k, efSearch, near, g.Distance, filter, g, lay)
		out := make([]FloatSearchResult, 0, len(nodes))
		for _, node := range nodes {
			out = append(out, FloatSearchResult{
				FloatNode: node.node.FloatNode,
				Distance:  node.dist,
			})
		}
		ReleaseFloatSearchCandidates(nodes)
		return out
	}
	return nil
}

// Len returns base-layer node count.
func (g *FloatGraph) Len() int {
	if len(g.layers) == 0 {
		return 0
	}
	return g.layers[0].size()
}

// Lookup returns the float32 vector for key in the base layer.
func (g *FloatGraph) Lookup(key uint64) ([]float32, bool) {
	if len(g.layers) == 0 {
		return nil, false
	}
	n, ok := g.layers[0].nodes[key]
	if !ok || n == nil {
		return nil, false
	}
	return n.Value, true
}

// LayerCount returns the number of HNSW layers (including empty trailing layers if any).
func (g *FloatGraph) LayerCount() int { return len(g.layers) }

// Delete removes a key from all layers.
func (g *FloatGraph) Delete(key uint64) bool {
	if len(g.layers) == 0 {
		return false
	}
	deleteLayer := map[int]struct{}{}
	var deleted bool
	dist := g.Distance
	if dist == nil {
		dist = EuclideanFloat32
	}
	for i, lay := range g.layers {
		node, ok := lay.nodes[key]
		if !ok {
			continue
		}
		delete(lay.nodes, key)
		node.isolate(g.M, dist)
		if len(lay.nodes) == 0 {
			deleteLayer[i] = struct{}{}
		}
		deleted = true
	}
	if len(deleteLayer) > 0 {
		newL := make([]*floatLayer, 0, len(g.layers)-len(deleteLayer))
		for i, lay := range g.layers {
			if _, ok := deleteLayer[i]; ok {
				continue
			}
			newL = append(newL, lay)
		}
		g.layers = newL
	}
	return deleted
}
