// Package hnsw implements an in-memory Hierarchical Navigable Small World index (Malkov &
// Yashunin, 2016) over int8 or float32 vectors, built for collections whose items are revised
// and expire.
//
// Every vector occupies a slot, a small dense integer that stays fixed for its lifetime.
// Vectors and base-layer links live in flat arrays indexed by slot, so following a link costs
// an array read. Callers keep their own per-item data in arrays by slot and filter with it.
//
// Two things differ from the textbook structure:
//
//   - Near-duplicates share a graph node. A vector much closer to an existing node than that
//     node is to its nearest neighbor joins the node's group and gets no links of its own.
//     Small edits of one fact therefore share few graph nodes, instead of one each that fill
//     each other's link lists and bury the version a search is looking for.
//   - Deletes are lazy. A deleted node stays navigable until a sweep, spread over later
//     writes, has rerouted every link that points at it. Then its slot is reused.
//
// An Index is safe for concurrent searches. Writes need exclusive access.
package hnsw

import (
	"fmt"
	"iter"
	"maps"
	"math"
	"math/rand"
	"slices"
	"sync"
	"time"
)

// Elem is a vector component type.
type Elem interface{ int8 | float32 }

// Graph indexes SQ8 vectors; FloatGraph indexes raw float32 vectors.
type (
	Graph      = Index[int8]
	FloatGraph = Index[float32]
)

// Node is a keyed vector.
type Node[T Elem] struct {
	Key   uint64
	Value []T
}

// MakeNode constructs an SQ8 node.
func MakeNode(key uint64, vec []int8) Node[int8] { return Node[int8]{Key: key, Value: vec} }

// MakeFloatNode constructs a float32 node.
func MakeFloatNode(key uint64, vec []float32) Node[float32] {
	return Node[float32]{Key: key, Value: vec}
}

const (
	noSlot = math.MaxUint32

	// A vector joins a node's group when its distance to the node is below groupRatio times
	// the distance from the node to its nearest neighbor (squared here, as all distances are).
	groupRatio = 0.25 * 0.25
	// Below this many graph nodes, neighbor distances say little about local density, so only
	// exact duplicates are grouped.
	minNodesToGroup = 256
	// Searches compare every member of the groups they reach, so a full group takes no more
	// and the next vector starts a new one.
	maxGroup = 1024

	// A sweep starts once dead nodes exceed 1/sweepFraction of the graph, and every write then
	// advances it by sweepStep slots. It finishes before that many nodes can die again.
	sweepFraction = 8
	sweepMinDead  = 64
	sweepStep     = 16
)

// Slot states. A slot that is not stateUsed is on the free list.
const (
	stateUsed  = 1 << iota
	stateLive  // holds a key; otherwise it was deleted
	stateChild // a group member without links; parent holds its node
	stateGroup // a node whose group is not empty
	stateDying // dead when the current sweep began, and reclaimed when it ends
)

// Index is an HNSW graph. Set the exported parameters before the first Add; EfSearch may be
// changed at any time that no search is running.
type Index[T Elem] struct {
	M              int // links per node on upper layers; the base layer has 2M
	EfConstruction int // beam width while inserting
	EfSearch       int // beam width while searching
	// NoGroups gives every vector a graph node of its own, as in the textbook structure. It is
	// there to measure what groups gain, and does not break up groups that already exist.
	NoGroups bool
	Rng      *rand.Rand

	space space[T]
	dims  int

	slots map[uint64]uint32 // key -> slot

	// By slot.
	keys   []uint64
	state  []uint8
	scale  []float32
	parent []uint32   // node of a group member
	upper  [][]uint32 // links on layers 1.., each layer being a count and M link slots
	vecs   chunked[T]
	base   chunked[uint32] // a count and 2M link slots

	groups map[uint32]*group
	free   []uint32

	entry    uint32
	maxLevel int
	nodes    int // slots in the graph: not free, not group members
	dead     int // graph nodes that are deleted and have no group

	sweeping bool
	cursor   int

	scratch sync.Pool // *scratch
}

// group holds the near-duplicates attached to a node.
type group struct {
	members []uint32
	radius  float32 // largest distance from the node to a member that ever joined (not squared)
}

// NewGraph returns an empty SQ8 index with cosine distance.
func NewGraph() *Graph { return New[int8](MetricCosine) }

// NewFloatGraph returns an empty float32 index with cosine distance.
func NewFloatGraph() *FloatGraph { return New[float32](MetricCosine) }

// New returns an empty index with default parameters.
func New[T Elem](metric Metric) *Index[T] {
	g := &Index[T]{
		M:              16,
		EfConstruction: 200,
		EfSearch:       64,
		Rng:            rand.New(rand.NewSource(time.Now().UnixNano())),
		space:          newSpace[T](metric),
	}
	g.reset()
	return g
}

func (g *Index[T]) reset() {
	g.dims = 0
	g.slots = make(map[uint64]uint32)
	g.keys, g.state, g.scale, g.parent, g.upper, g.free = nil, nil, nil, nil, nil, nil
	g.vecs, g.base = chunked[T]{}, chunked[uint32]{}
	g.groups = make(map[uint32]*group)
	g.entry, g.maxLevel = noSlot, -1
	g.nodes, g.dead = 0, 0
	g.sweeping, g.cursor = false, 0
}

// Metric returns the index's distance metric.
func (g *Index[T]) Metric() Metric { return g.space.metric }

// Len returns the number of keys in the index.
func (g *Index[T]) Len() int { return len(g.slots) }

// Nodes returns the number of live graph nodes, which is below Len when near-duplicates share one.
func (g *Index[T]) Nodes() int { return g.nodes - g.dead }

// Slots returns the number of slots ever allocated. Every slot is below it.
func (g *Index[T]) Slots() int { return len(g.keys) }

// Dims returns the vector dimension, or 0 while the index is empty.
func (g *Index[T]) Dims() int { return g.dims }

// LayerCount returns the number of layers.
func (g *Index[T]) LayerCount() int { return g.maxLevel + 1 }

// Slot returns the slot of key.
func (g *Index[T]) Slot(key uint64) (uint32, bool) {
	s, ok := g.slots[key]
	return s, ok
}

// Keys yields every key in the index. The index must not be changed meanwhile.
func (g *Index[T]) Keys() iter.Seq[uint64] { return maps.Keys(g.slots) }

// Key returns the key in a slot.
func (g *Index[T]) Key(slot uint32) uint64 { return g.keys[slot] }

// Lookup returns the vector stored under key. It is only valid until the next write.
func (g *Index[T]) Lookup(key uint64) ([]T, bool) {
	s, ok := g.slots[key]
	if !ok {
		return nil, false
	}
	return g.vec(s), true
}

// Distance returns the distance between two vectors as searches report it.
func (g *Index[T]) Distance(a, b []T) float32 { return g.space.distance(a, b) }

func (g *Index[T]) vec(s uint32) []T { return g.vecs.at(s) }

func (g *Index[T]) between(a, b uint32) float32 {
	return g.space.dist(g.vec(a), g.scale[a], g.vec(b), g.scale[b])
}

// linkable reports whether s is worth linking to: live, or leading to live group members.
func (g *Index[T]) linkable(s uint32) bool { return g.state[s]&(stateLive|stateGroup) != 0 }

// row returns where s keeps its links on a layer: their count, then their slots.
func (g *Index[T]) row(s uint32, level int) []uint32 {
	if level == 0 {
		return g.base.at(s)
	}
	return g.upper[s][(level-1)*(g.M+1) : level*(g.M+1)]
}

func (g *Index[T]) links(s uint32, level int) []uint32 {
	l := g.row(s, level)
	return l[1 : 1+l[0]]
}

func (g *Index[T]) setLinks(s uint32, level int, to []uint32) {
	l := g.row(s, level)
	l[0] = uint32(copy(l[1:], to))
}

func (g *Index[T]) maxLinks(level int) int {
	if level == 0 {
		return 2 * g.M
	}
	return g.M
}

func (g *Index[T]) level(s uint32) int { return len(g.upper[s]) / (g.M + 1) }

func (g *Index[T]) alloc(key uint64, vec []T, scale float32) uint32 {
	var s uint32
	if n := len(g.free); n > 0 {
		s = g.free[n-1]
		g.free = g.free[:n-1]
	} else {
		s = uint32(len(g.keys))
		g.keys = append(g.keys, 0)
		g.state = append(g.state, 0)
		g.scale = append(g.scale, 0)
		g.parent = append(g.parent, noSlot)
		g.upper = append(g.upper, nil)
		g.vecs.grow()
		g.base.grow()
	}
	g.keys[s], g.state[s], g.scale[s] = key, stateUsed|stateLive, scale
	copy(g.vec(s), vec)
	g.slots[key] = s
	return s
}

func (g *Index[T]) release(s uint32) {
	g.state[s], g.parent[s], g.upper[s] = 0, noSlot, nil
	g.base.at(s)[0] = 0
	g.free = append(g.free, s)
}

// Add inserts nodes, replacing any that have the same key. Vectors are copied.
func (g *Index[T]) Add(nodes ...Node[T]) {
	for _, n := range nodes {
		g.add(n.Key, n.Value)
	}
}

func (g *Index[T]) add(key uint64, vec []T) {
	g.Delete(key)
	if g.dims == 0 {
		if len(vec) == 0 {
			panic("hnsw: empty vector")
		}
		g.setDims(len(vec))
	}
	if len(vec) != g.dims {
		panic(fmt.Sprintf("hnsw: dimension mismatch: index %d, vector %d", g.dims, len(vec)))
	}
	defer g.sweep()

	scale := g.space.scale(vec)
	level := g.randomLevel()
	if g.maxLevel < 0 {
		g.makeNode(g.alloc(key, vec, scale), level)
		return
	}

	// Find the neighbors on every layer first. The vector may turn out to need no node.
	sc := g.getScratch()
	defer g.scratch.Put(sc)
	q := query[T]{vec: vec, scale: scale}
	at := g.descend(q, g.maxLevel, level)
	top := min(level, g.maxLevel)
	chosen := make([][]scored, top+1)
	for l := top; l >= 0; l-- {
		found := g.beam(sc, q, at, max(g.EfConstruction, g.M), l)
		if len(found) == 0 {
			continue // nothing linkable here; keep descending from the same point
		}
		at = found[0]
		if l == 0 && !g.NoGroups {
			if n, ok := g.groupFor(vec, found); ok {
				g.join(g.alloc(key, vec, scale), n)
				return
			}
		}
		chosen[l] = g.choose(found, g.M)
	}

	s := g.alloc(key, vec, scale)
	g.makeNode(s, level)
	links := make([]uint32, 0, 2*g.M)
	for l, near := range chosen {
		links = links[:0]
		for _, n := range near {
			links = append(links, n.slot)
		}
		g.setLinks(s, l, links)
		for _, n := range near {
			g.linkBack(n, s, l)
		}
	}
}

func (g *Index[T]) setDims(dims int) {
	g.dims = dims
	g.vecs = newChunked[T](dims, int(elemSize[T]()))
	g.base = newChunked[uint32](2*g.M+1, 4)
}

// makeNode turns a freshly allocated slot into a graph node without links.
func (g *Index[T]) makeNode(s uint32, level int) {
	if level > 0 {
		g.upper[s] = make([]uint32, level*(g.M+1))
	}
	g.nodes++
	if level > g.maxLevel {
		g.entry, g.maxLevel = s, level
	}
}

// randomLevel draws a layer with P(level >= l) = M^-l.
func (g *Index[T]) randomLevel() int {
	return int(-math.Log(1-g.Rng.Float64()) / math.Log(float64(max(g.M, 2))))
}

// choose picks up to m of found (sorted by distance) by the HNSW heuristic: skip a candidate
// that is closer to one already chosen than to the target, since it is reachable from there.
func (g *Index[T]) choose(found []scored, m int) []scored {
	out := make([]scored, 0, m)
	for _, c := range found {
		if len(out) == m {
			break
		}
		if !slices.ContainsFunc(out, func(o scored) bool { return g.between(c.slot, o.slot) < c.dist }) {
			out = append(out, c)
		}
	}
	return out
}

// linkBack adds a link from n to s, which is n.dist away, pruning n's links if they are full.
func (g *Index[T]) linkBack(n scored, s uint32, level int) {
	links := g.links(n.slot, level)
	if len(links) < g.maxLinks(level) {
		g.setLinks(n.slot, level, append(slices.Clone(links), s))
		return
	}
	all := make([]scored, 0, len(links)+1)
	all = append(all, scored{s, n.dist})
	for _, x := range links {
		if g.linkable(x) {
			all = append(all, scored{x, g.between(n.slot, x)})
		}
	}
	slices.SortFunc(all, byDistance)
	kept := make([]uint32, 0, len(links))
	for _, x := range g.choose(all, g.maxLinks(level)) {
		kept = append(kept, x.slot)
	}
	g.setLinks(n.slot, level, kept)
}

// groupFor returns the node whose group vec should join, if any. found holds the nodes nearest
// to vec; the nearest one whose group has room decides.
func (g *Index[T]) groupFor(vec []T, found []scored) (scored, bool) {
	for _, n := range found {
		if gr := g.groups[n.slot]; gr != nil && len(gr.members) >= maxGroup {
			continue
		}
		return n, g.nearDuplicate(vec, n)
	}
	return scored{}, false
}

func (g *Index[T]) nearDuplicate(vec []T, n scored) bool {
	if slices.Equal(vec, g.vec(n.slot)) { // rounding can leave n.dist just above 0
		return true
	}
	if g.Nodes() < minNodesToGroup {
		return false
	}
	nearest := float32(math.Inf(1))
	for _, x := range g.links(n.slot, 0) {
		// Links to copies of n itself, made when its group was full, say nothing about density.
		if d := g.between(n.slot, x); g.linkable(x) && d > n.dist {
			nearest = min(nearest, d)
		}
	}
	return !math.IsInf(float64(nearest), 1) && n.dist < groupRatio*nearest
}

func (g *Index[T]) join(s uint32, n scored) {
	gr := g.groups[n.slot]
	if gr == nil {
		gr = &group{}
		g.groups[n.slot] = gr
		g.state[n.slot] |= stateGroup
	}
	gr.members = append(gr.members, s)
	gr.radius = max(gr.radius, root(n.dist))
	g.state[s] |= stateChild
	g.parent[s] = n.slot
}

// Delete removes a key and reports whether it was present.
func (g *Index[T]) Delete(key uint64) bool {
	s, ok := g.slots[key]
	if !ok {
		return false
	}
	delete(g.slots, key)
	if len(g.slots) == 0 {
		g.reset() // also lets the next vector choose a new dimension
		return true
	}
	if g.state[s]&stateChild == 0 {
		g.state[s] &^= stateLive
		if g.state[s]&stateGroup == 0 {
			g.dead++
		}
	} else {
		p := g.parent[s]
		gr := g.groups[p]
		i := slices.Index(gr.members, s)
		gr.members[i] = gr.members[len(gr.members)-1]
		gr.members = gr.members[:len(gr.members)-1]
		g.release(s)
		if len(gr.members) == 0 {
			delete(g.groups, p)
			g.state[p] &^= stateGroup
			if g.state[p]&stateLive == 0 {
				g.dead++
			}
		}
	}
	g.sweep()
	return true
}

// sweep does a slice of the background work that frees dead nodes: it visits every node and
// reroutes its links around them. New links never point at dead nodes, so when the visit is
// complete nothing points at the ones that were dead when it began.
func (g *Index[T]) sweep() {
	if !g.sweeping {
		if g.dead < sweepMinDead || g.dead*sweepFraction < g.nodes {
			return
		}
		for s, st := range g.state {
			if st&stateUsed != 0 && st&stateChild == 0 && !g.linkable(uint32(s)) {
				g.state[s] |= stateDying
			}
		}
		g.sweeping, g.cursor = true, 0
	}
	for range sweepStep {
		if g.cursor == len(g.state) {
			g.finishSweep()
			return
		}
		s := uint32(g.cursor)
		g.cursor++
		if st := g.state[s]; st&stateUsed == 0 || st&(stateChild|stateDying) != 0 {
			continue
		}
		for l := g.level(s); l >= 0; l-- {
			g.reroute(s, l)
		}
	}
}

// maxDeadHops bounds how many dead nodes a reroute walks through to find live ones.
const maxDeadHops = 64

// reroute drops s's links to dead nodes and adds links to the live nodes they led to.
func (g *Index[T]) reroute(s uint32, level int) {
	kept := make([]uint32, 0, g.maxLinks(level))
	var dead []uint32
	for _, x := range g.links(s, level) {
		if g.linkable(x) {
			kept = append(kept, x)
		} else {
			dead = append(dead, x)
		}
	}
	if len(dead) == 0 {
		return
	}
	var beyond []scored
	for i := 0; i < len(dead) && i < maxDeadHops; i++ {
		for _, y := range g.links(dead[i], level) {
			switch {
			case y == s:
			case !g.linkable(y):
				if !slices.Contains(dead, y) {
					dead = append(dead, y)
				}
			case !slices.Contains(kept, y):
				beyond = append(beyond, scored{y, g.between(s, y)})
			}
		}
	}
	slices.SortFunc(beyond, byDistance)
	for _, c := range beyond {
		if len(kept) == cap(kept) {
			break
		}
		if !slices.ContainsFunc(kept, func(k uint32) bool { return k == c.slot || g.between(c.slot, k) < c.dist }) {
			kept = append(kept, c.slot)
		}
	}
	g.setLinks(s, level, kept)
}

func (g *Index[T]) finishSweep() {
	g.sweeping = false
	for i := range g.state {
		s := uint32(i)
		if g.state[s]&stateDying == 0 {
			continue
		}
		g.release(s)
		g.nodes--
		g.dead--
	}
	if g.state[g.entry]&stateUsed != 0 {
		return
	}
	g.entry, g.maxLevel = noSlot, -1
	for i, st := range g.state {
		if s := uint32(i); st&stateUsed != 0 && st&stateChild == 0 && g.level(s) > g.maxLevel {
			g.entry, g.maxLevel = s, g.level(s)
		}
	}
}

// chunked is a growable array of fixed-size rows that never moves them.
type chunked[T any] struct {
	width  int // elements per row
	shift  uint
	chunks [][]T
	rows   int
}

// newChunked sizes chunks at about 1 MiB, so small indexes stay small.
func newChunked[T any](width, elemSize int) chunked[T] {
	c := chunked[T]{width: width, shift: 4}
	for c.shift < 12 && width*elemSize<<(c.shift+1) <= 1<<20 {
		c.shift++
	}
	return c
}

func (c *chunked[T]) grow() {
	if c.rows>>c.shift == len(c.chunks) {
		c.chunks = append(c.chunks, make([]T, c.width<<c.shift))
	}
	c.rows++
}

func (c *chunked[T]) at(row uint32) []T {
	i := int(row&(1<<c.shift-1)) * c.width
	return c.chunks[row>>c.shift][i : i+c.width : i+c.width]
}

// used returns the rows in use, one slice per chunk.
func (c *chunked[T]) used() [][]T {
	out := make([][]T, len(c.chunks))
	for i, chunk := range c.chunks {
		out[i] = chunk[:min(c.rows-i<<c.shift, 1<<c.shift)*c.width]
	}
	return out
}
