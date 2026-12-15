// Package hnsw implements a Hierarchical Navigable Small World graph over SQ8 ([]int8) vectors.
// Adapted from github.com/coder/hnsw (CC0), specialized for uint64 keys and int8 values,
// with SearchFiltered for predicate-gated traversal.
package hnsw

import (
	"fmt"
	"math"
	"math/rand"
	"slices"
	"time"
)

// Node is a point in the index.
type Node struct {
	Key   uint64
	Value []int8
}

// MakeNode constructs a node.
func MakeNode(key uint64, vec []int8) Node {
	return Node{Key: key, Value: vec}
}

// layerNeighborRef is one undirected edge in a layer, sorted by key in the slice.
type layerNeighborRef struct {
	key  uint64
	node *layerNode
}

func layerNeighborSearch(s []layerNeighborRef, key uint64) (int, bool) {
	return slices.BinarySearchFunc(s, key, func(r layerNeighborRef, k uint64) int {
		if r.key < k {
			return -1
		}
		if r.key > k {
			return 1
		}
		return 0
	})
}

func layerNeighborUpsert(s []layerNeighborRef, key uint64, node *layerNode) []layerNeighborRef {
	i, found := layerNeighborSearch(s, key)
	if found {
		s[i].node = node
		return s
	}
	var zero layerNeighborRef
	s = append(s, zero)
	copy(s[i+1:], s[i:])
	s[i] = layerNeighborRef{key: key, node: node}
	return s
}

func layerNeighborRemove(s []layerNeighborRef, key uint64) []layerNeighborRef {
	i, found := layerNeighborSearch(s, key)
	if !found {
		return s
	}
	return slices.Delete(s, i, i+1)
}

func layerNeighborHas(s []layerNeighborRef, key uint64) bool {
	_, ok := layerNeighborSearch(s, key)
	return ok
}

func layerNodePtrSliceContains(nodes []*layerNode, x *layerNode) bool {
	for _, n := range nodes {
		if n.Key == x.Key {
			return true
		}
	}
	return false
}

type layerNode struct {
	Node
	neighbors []layerNeighborRef // sorted by key, len <= M after pruning
}

// addNeighbor adds a bidirectional link and prunes to at most m neighbors using the
// diverse-neighbor heuristic from HNSW (Malkov & Yashunin, Algorithm 4 / Sec. 4.2):
// prefer neighbors that are not much closer to each other than to n.
func (n *layerNode) addNeighbor(newNode *layerNode, m int, dist DistanceFunc) {
	n.neighbors = layerNeighborUpsert(n.neighbors, newNode.Key, newNode)
	if len(n.neighbors) <= m {
		return
	}

	cands := borrowInt8PruneCand(len(n.neighbors))
	for _, nb := range n.neighbors {
		cands = append(cands, int8PruneCand{node: nb.node, d: dist(nb.node.Value, n.Value)})
	}
	slices.SortFunc(cands, func(a, b int8PruneCand) int {
		if a.d < b.d {
			return -1
		}
		if a.d > b.d {
			return 1
		}
		return 0
	})

	selected := make([]*layerNode, 0, m)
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
		if !layerNodePtrSliceContains(selected, c.node) {
			selected = append(selected, c.node)
		}
	}
	releaseInt8PruneCand(cands)

	newNeighbors := make([]layerNeighborRef, 0, len(selected))
	for _, node := range selected {
		newNeighbors = append(newNeighbors, layerNeighborRef{key: node.Key, node: node})
	}
	slices.SortFunc(newNeighbors, func(a, b layerNeighborRef) int {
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
			ref.node.neighbors = layerNeighborRemove(ref.node.neighbors, n.Key)
			ref.node.replenish(m, dist)
		}
	}
	n.neighbors = newNeighbors
}

type searchCandidate struct {
	node *layerNode
	dist float32
}

func (s searchCandidate) Less(o searchCandidate) bool { return s.dist < o.dist }

func cmpSearchCandAsc(a, target searchCandidate) int {
	if a.dist < target.dist {
		return -1
	}
	if a.dist > target.dist {
		return 1
	}
	return 0
}

// insertSearchCandSorted keeps result sorted ascending by dist; cap is max length (efBuf).
func insertSearchCandSorted(result []searchCandidate, c searchCandidate, cap int) []searchCandidate {
	idx, _ := slices.BinarySearchFunc(result, c, cmpSearchCandAsc)
	if len(result) < cap {
		result = append(result, searchCandidate{})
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

// search greedy layer search. Caller must call ReleaseSearchCandidates when done.
// lay is the layer currently being searched; neighbor pointers are resolved via
// lay.nodes so dangling refs after Delete are skipped safely.
func (n *layerNode) search(k, efSearch int, target []int8, distance DistanceFunc, filter func(uint64) bool, g *Graph, lay *layer) []searchCandidate {
	efBuf := efSearch
	if k > efBuf {
		efBuf = k
	}

	// Local visited set so concurrent Search under RLock does not share Graph stamps.
	visited := make(map[uint64]struct{}, efSearch*4)

	heapData := borrowSearchCand(efSearch)
	candidates := Heap[searchCandidate]{}
	candidates.Init(heapData)
	entryDist := distance(n.Value, target)
	candidates.Push(searchCandidate{node: n, dist: entryDist})

	result := borrowSearchCand(efBuf)

	if filter == nil || filter(n.Key) {
		result = insertSearchCandSorted(result, searchCandidate{node: n, dist: entryDist}, efBuf)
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
			var neighbor *layerNode
			if lay != nil {
				neighbor = lay.nodes[neighborID]
			}
			if neighbor == nil {
				continue
			}

			dist := distance(neighbor.Value, target)
			cand := searchCandidate{node: neighbor, dist: dist}

			// Always expand through filtered-out nodes so temporal/attribute filters
			// cannot strand the search in a dead region of the graph.
			if filter == nil || filter(neighborID) {
				if len(result) < efBuf {
					result = insertSearchCandSorted(result, cand, efBuf)
				} else if dist < result[len(result)-1].dist {
					result = insertSearchCandSorted(result, cand, efBuf)
				}
			}

			candidates.Push(searchCandidate{node: neighbor, dist: dist})
			if candidates.Len() > efSearch {
				candidates.PopLast()
			}
		}
	}

	releaseSearchCand(candidates.Slice())

	out := result
	if len(out) > k {
		out = out[:k]
	}
	return out
}

func (n *layerNode) replenish(m int, dist DistanceFunc) {
	if len(n.neighbors) >= m {
		return
	}
	for _, nbRef := range n.neighbors {
		neighbor := nbRef.node
		for _, candRef := range neighbor.neighbors {
			if candRef.node == n {
				continue
			}
			if layerNeighborHas(n.neighbors, candRef.key) {
				continue
			}
			n.addNeighbor(candRef.node, m, dist)
			if len(n.neighbors) >= m {
				return
			}
		}
	}
}

func (n *layerNode) isolate(m int, dist DistanceFunc) {
	for _, ref := range n.neighbors {
		ref.node.neighbors = layerNeighborRemove(ref.node.neighbors, n.Key)
	}
	for _, ref := range n.neighbors {
		ref.node.replenish(m, dist)
	}
}

type layer struct {
	nodes map[uint64]*layerNode
}

func (l *layer) entry() *layerNode {
	if l == nil {
		return nil
	}
	for _, node := range l.nodes {
		return node
	}
	return nil
}

// resolveSearchPoint picks a live start node for a layer: prefer elevator when
// still present, otherwise fall back to an arbitrary live entry.
func (g *Graph) resolveSearchPoint(lay *layer, elevator *uint64) *layerNode {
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

func (l *layer) size() int {
	if l == nil {
		return 0
	}
	return len(l.nodes)
}

// DistanceMetric identifies the metric serialized with Export/Import.
type DistanceMetric byte

const (
	MetricCosine DistanceMetric = 1
	MetricL2     DistanceMetric = 2
)

// Graph is an HNSW index over uint64 keys and int8 vectors.
// Callers must serialize mutating calls if used concurrently.
type Graph struct {
	Distance       DistanceFunc
	Metric         DistanceMetric // used by Export/Import; keep in sync with Distance
	Rng            *rand.Rand
	M              int
	Ml             float64
	EfSearch       int
	EfConstruction int // beam width during Add; 0 means use EfSearch
	layers         []*layer
}

func defaultRand() *rand.Rand {
	return rand.New(rand.NewSource(time.Now().UnixNano()))
}

// ReleaseSearchCandidates returns search buffers to the pool.
func ReleaseSearchCandidates(s []searchCandidate) {
	if len(s) == 0 {
		return
	}
	releaseSearchCand(s[:cap(s)])
}

// NewGraph returns defaults suitable for dense embeddings (M=16, cosine).
func NewGraph() *Graph {
	return &Graph{
		M:              16,
		Ml:             0.25,
		Distance:       CosineDistance,
		Metric:         MetricCosine,
		EfSearch:       64,
		EfConstruction: 200,
		Rng:            defaultRand(),
	}
}

func (g *Graph) efConstruction() int {
	if g.EfConstruction > 0 {
		return g.EfConstruction
	}
	return g.EfSearch
}

func maxLevel(ml float64, numNodes int) int {
	if ml == 0 {
		panic("hnsw: Ml must be > 0")
	}
	if numNodes == 0 {
		return 1
	}
	l := math.Log(float64(numNodes))
	l /= math.Log(1 / ml)
	return int(math.Round(l)) + 1
}

func (g *Graph) randomLevel() int {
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

func (g *Graph) assertDims(n []int8) {
	if len(g.layers) == 0 {
		return
	}
	if d := g.Dims(); d != len(n) {
		panic(fmt.Sprint("hnsw: dimension mismatch: ", d, " != ", len(n)))
	}
}

// Dims returns vector dimensionality or 0 if empty.
func (g *Graph) Dims() int {
	if len(g.layers) == 0 {
		return 0
	}
	return len(g.layers[0].entry().Value)
}

func ptr[T any](v T) *T { return &v }

// Add inserts or replaces a node.
func (g *Graph) Add(nodes ...Node) {
	for _, node := range nodes {
		key := node.Key
		vec := node.Value
		g.assertDims(vec)
		insertLevel := g.randomLevel()
		for insertLevel >= len(g.layers) {
			g.layers = append(g.layers, &layer{})
		}
		var elevator *uint64
		preLen := g.Len()
		mCap := g.M

		for i := len(g.layers) - 1; i >= 0; i-- {
			layer := g.layers[i]
			newNode := &layerNode{
				Node:      Node{Key: key, Value: vec},
				neighbors: make([]layerNeighborRef, 0, mCap),
			}

			if layer.entry() == nil {
				if layer.nodes == nil {
					layer.nodes = make(map[uint64]*layerNode, 1024)
				}
				layer.nodes[key] = newNode
				continue
			}

			searchPoint := g.resolveSearchPoint(layer, elevator)
			if searchPoint == nil {
				if layer.nodes == nil {
					layer.nodes = make(map[uint64]*layerNode, 1024)
				}
				layer.nodes[key] = newNode
				continue
			}
			if g.Distance == nil {
				panic("hnsw: Distance must be set")
			}

			if i > insertLevel {
				neighborhood := searchPoint.search(1, 1, vec, g.Distance, nil, g, layer)
				if len(neighborhood) == 0 {
					elevator = nil
					continue
				}
				elevator = ptr(neighborhood[0].node.Key)
				ReleaseSearchCandidates(neighborhood)
			} else {
				neighborhood := searchPoint.search(g.efConstruction(), g.efConstruction(), vec, g.Distance, nil, g, layer)
				if len(neighborhood) == 0 {
					panic("hnsw: empty neighborhood during insert")
				}

				slices.SortFunc(neighborhood, func(a, b searchCandidate) int {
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
					layer.nodes = make(map[uint64]*layerNode, 1024)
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
				ReleaseSearchCandidates(neighborhood)
			}
		}

		if g.Len() != preLen+1 {
			if len(g.layers) > 0 && g.layers[len(g.layers)-1].entry() == nil {
				g.layers = g.layers[:len(g.layers)-1]
			}
		}
	}
}

// Search returns k nearest nodes (unfiltered).
func (g *Graph) Search(near []int8, k int) []Node {
	sr := g.searchInternal(near, k, nil)
	out := make([]Node, len(sr))
	for i, x := range sr {
		out[i] = x.Node
	}
	return out
}

// SearchWithDistance is unfiltered search with distances.
func (g *Graph) SearchWithDistance(near []int8, k int) []SearchResult {
	return g.searchInternal(near, k, nil)
}

// SearchFiltered runs k-NN with optional predicate: failing IDs are not expanded and not returned.
func (g *Graph) SearchFiltered(near []int8, k int, filter func(uint64) bool) []SearchResult {
	return g.searchInternal(near, k, filter)
}

// SearchResult is one neighbor with distance.
type SearchResult struct {
	Node
	Distance float32
}

func (g *Graph) searchInternal(near []int8, k int, filter func(uint64) bool) []SearchResult {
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
			ReleaseSearchCandidates(nodes)
			continue
		}
		nodes := searchPoint.search(k, efSearch, near, g.Distance, filter, g, lay)
		out := make([]SearchResult, 0, len(nodes))
		for _, node := range nodes {
			out = append(out, SearchResult{
				Node:     node.node.Node,
				Distance: node.dist,
			})
		}
		ReleaseSearchCandidates(nodes)
		return out
	}
	return nil
}

// Len returns base-layer node count.
func (g *Graph) Len() int {
	if len(g.layers) == 0 {
		return 0
	}
	return g.layers[0].size()
}

// Delete removes a key from all layers.
func (g *Graph) Delete(key uint64) bool {
	if len(g.layers) == 0 {
		return false
	}
	deleteLayer := map[int]struct{}{}
	var deleted bool
	dist := g.Distance
	if dist == nil {
		dist = CosineDistance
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
		newL := make([]*layer, 0, len(g.layers)-len(deleteLayer))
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

// Lookup returns the vector for key in the base layer.
func (g *Graph) Lookup(key uint64) ([]int8, bool) {
	if len(g.layers) == 0 {
		return nil, false
	}
	node, ok := g.layers[0].nodes[key]
	if !ok {
		return nil, false
	}
	return node.Value, true
}

// Layers exposes layer count (for export).
func (g *Graph) LayerCount() int { return len(g.layers) }
