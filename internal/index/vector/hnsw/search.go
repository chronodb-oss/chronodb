package hnsw

import (
	"cmp"
	"iter"
	"math"
	"slices"
)

// Result is one search hit.
type Result struct {
	Key      uint64
	Distance float32
}

// Match reports whether the item in a slot may be returned. A nil Match accepts everything.
type Match func(slot uint32) bool

type scored struct {
	slot uint32
	dist float32
}

func byDistance(a, b scored) int { return cmp.Compare(a.dist, b.dist) }

func root(d float32) float32 { return float32(math.Sqrt(float64(d))) }

type query[T Elem] struct {
	vec   []T
	scale float32
}

func (g *Index[T]) query(vec []T) query[T] {
	if len(vec) != g.dims {
		panic("hnsw: query dimension mismatch")
	}
	return query[T]{vec: vec, scale: g.space.scale(vec)}
}

func (g *Index[T]) distTo(q query[T], s uint32) float32 {
	return g.space.dist(q.vec, q.scale, g.vec(s), g.scale[s])
}

// scratch is the working memory of one search.
type scratch struct {
	visited  []uint32 // by slot: the stamp of the last search that saw it
	stamp    uint32
	frontier []scored // min-heap of nodes to expand
	beam     []scored // max-heap of the best nodes so far
	top      []scored // max-heap of the best items so far
}

func (g *Index[T]) getScratch() *scratch {
	sc, _ := g.scratch.Get().(*scratch)
	if sc == nil {
		sc = &scratch{}
	}
	if len(sc.visited) < len(g.keys) {
		sc.visited = make([]uint32, len(g.keys)+len(g.keys)/4+16)
		sc.stamp = 0
	}
	return sc
}

func (sc *scratch) begin() {
	sc.stamp++
	if sc.stamp == 0 { // wrapped around: old stamps would look current
		clear(sc.visited)
		sc.stamp = 1
	}
	sc.frontier, sc.beam, sc.top = sc.frontier[:0], sc.beam[:0], sc.top[:0]
}

// visit marks s and reports whether this search had not seen it.
func (sc *scratch) visit(s uint32) bool {
	if sc.visited[s] == sc.stamp {
		return false
	}
	sc.visited[s] = sc.stamp
	return true
}

// descend walks greedily from the entry point on layer `from` down to the layer above `to`.
func (g *Index[T]) descend(q query[T], from, to int) scored {
	at := scored{g.entry, g.distTo(q, g.entry)}
	for l := from; l > to; l-- {
		for moved := true; moved; {
			moved = false
			for _, n := range g.links(at.slot, l) {
				if d := g.distTo(q, n); d < at.dist {
					at, moved = scored{n, d}, true
				}
			}
		}
	}
	return at
}

// beam returns the ef nearest linkable nodes it can reach on a layer, nearest first. Nodes
// that are not linkable are still walked through.
func (g *Index[T]) beam(sc *scratch, q query[T], from scored, ef, level int) []scored {
	sc.begin()
	sc.visit(from.slot)
	sc.frontier = append(sc.frontier, from)
	if g.linkable(from.slot) {
		sc.beam = append(sc.beam, from)
	}
	for len(sc.frontier) > 0 {
		c := popMin(&sc.frontier)
		if len(sc.beam) >= ef && c.dist > sc.beam[0].dist {
			break
		}
		for _, n := range g.links(c.slot, level) {
			if !sc.visit(n) {
				continue
			}
			d := g.distTo(q, n)
			if len(sc.beam) >= ef && d >= sc.beam[0].dist {
				continue
			}
			pushMin(&sc.frontier, scored{n, d})
			if g.linkable(n) {
				pushBounded(&sc.beam, scored{n, d}, ef)
			}
		}
	}
	out := slices.Clone(sc.beam)
	slices.SortFunc(out, byDistance)
	return out
}

// Filter restricts a search. The zero Filter accepts every item.
type Filter struct {
	Match Match
	// Within, if set, yields every slot that Match could accept (others are allowed), and Size
	// is about how many it yields. It lets a scan skip the rest of the index.
	Within iter.Seq[uint32]
	Size   int
	// Slow, if set, reports whether Match has to look a slot's item up elsewhere to decide.
	// It only informs the choice of route.
	Slow func(slot uint32) bool
}

// Costs, roughly in nanoseconds. Only their ratios matter. They were fitted to timings of both
// routes on x86, with SQ8 and float32 vectors of 128 to 768 dimensions and 1 to 50 revisions of
// each fact. A distance costs distBase plus distPerDim per dimension when a scan reads vectors
// in order; a walk reads them from scattered places, which adds jumpCost. A filter check costs
// the same whatever the dimensions, so it matters less next to a distance as vectors grow.
const (
	distBase        = 11.0
	distPerDim      = 0.6
	jumpCost        = 150.0
	linksPerStep    = 17 // distances computed per node an unfiltered walk expands
	matchCost       = 3.0
	lookupCost      = 250.0 // finding an item by key, for Filter.Within or a slow match
	plannerSamples  = 512
	minItemsToWalk  = 256
	scanBudgetSlack = 1.2
)

// Search returns the k nearest items that pass the filter, nearest first.
//
// It either walks the graph, which is approximate (see EfSearch), or compares the query with
// every item that passes, whichever it expects to be cheaper. The fewer items pass, the
// further a walk has to go to find k of them and the less there is to scan. A walk that turns
// out to cost more than the scan would have is abandoned for it.
func (g *Index[T]) Search(vec []T, k int, f Filter) []Result {
	if k <= 0 || len(g.slots) == 0 {
		return nil
	}
	walk, budget := g.plan(k, f)
	if walk {
		if found, ok := g.walk(vec, k, f.Match, budget); ok {
			return found
		}
	}
	return g.scan(vec, k, f)
}

// plan decides whether to walk, and how many distances a walk may compute.
func (g *Index[T]) plan(k int, f Filter) (walk bool, budget int) {
	candidates, perCandidate := float64(len(g.slots)), matchCost
	if f.Within != nil && f.Size < len(g.slots) {
		candidates, perCandidate = float64(f.Size), lookupCost
	}
	if candidates < minItemsToWalk {
		return false, 0
	}
	pass := selectivity{items: 1, nodes: 1}
	if f.Match != nil {
		pass = g.sample(plannerSamples, f)
	}
	perCandidate += pass.slow * lookupCost
	matches := min(candidates, pass.items*float64(len(g.slots)))
	// Every node that passes holds an item that does. Items are sampled more often than nodes,
	// so this bound corrects a node sample that came out too high.
	nodes := min(pass.nodes, matches/float64(max(g.Nodes(), 1)))
	c := routeCosts(g.dims, max(g.EfSearch, k), candidates, perCandidate, matches, nodes)
	return c.walk < c.scan, int(c.scan * scanBudgetSlack / c.walkDist)
}

// costs are the expected costs of the two routes, and of one distance computed by a walk.
type costs struct{ walk, scan, walkDist float64 }

// routeCosts estimates both routes. A scan checks candidates at perCandidate each and computes
// a distance for each of the matches. A walk expands about ef/nodeFraction nodes, since only
// that fraction of the nodes it reaches has a matching item.
func routeCosts(dims, ef int, candidates, perCandidate, matches, nodeFraction float64) costs {
	dist := distBase + distPerDim*float64(dims)
	walkDist := dist + jumpCost
	return costs{
		walk:     float64(ef) / nodeFraction * linksPerStep * walkDist,
		scan:     candidates*perCandidate + matches*dist,
		walkDist: walkDist,
	}
}

// walk searches the graph with a beam of max(EfSearch, k) nodes, counting only nodes that have
// a matching item. It reports false if it ran over budget or did not find k items.
func (g *Index[T]) walk(vec []T, k int, match Match, budget int) ([]Result, bool) {
	q := g.query(vec)
	ef := max(g.EfSearch, k)
	sc := g.getScratch()
	defer g.scratch.Put(sc)
	from := g.descend(q, g.maxLevel, 0)
	sc.begin()
	sc.visit(from.slot)
	sc.frontier = append(sc.frontier, from)
	g.offer(sc, q, from, k, ef, match)
	for len(sc.frontier) > 0 {
		c := popMin(&sc.frontier)
		if len(sc.beam) >= ef && c.dist > sc.beam[0].dist {
			break
		}
		for _, n := range g.links(c.slot, 0) {
			if !sc.visit(n) {
				continue
			}
			budget--
			d := g.distTo(q, n)
			if len(sc.beam) >= ef && d >= sc.beam[0].dist {
				continue
			}
			pushMin(&sc.frontier, scored{n, d})
			g.offer(sc, q, scored{n, d}, k, ef, match)
		}
		if budget < 0 {
			return nil, false
		}
	}
	return g.results(sc), len(sc.top) == k
}

// offer considers a node's items for the results, and the node for the beam.
func (g *Index[T]) offer(sc *scratch, q query[T], n scored, k, ef int, match Match) {
	matched := false
	if g.state[n.slot]&stateLive != 0 && (match == nil || match(n.slot)) {
		matched = true
		pushBounded(&sc.top, n, k)
	}
	if g.state[n.slot]&stateGroup != 0 {
		gr := g.groups[n.slot]
		// No member can be closer than this.
		reach := max(0, root(n.dist)-gr.radius)
		useful := len(sc.top) < k || reach*reach <= sc.top[0].dist
		for _, s := range gr.members {
			if match != nil && !match(s) {
				continue
			}
			matched = true
			if !useful {
				break
			}
			pushBounded(&sc.top, scored{s, g.distTo(q, s)}, k)
		}
	}
	if matched {
		pushBounded(&sc.beam, n, ef)
	}
}

// scan compares the query with every item that passes the filter, so its answer is exact.
func (g *Index[T]) scan(vec []T, k int, f Filter) []Result {
	q := g.query(vec)
	sc := g.getScratch()
	defer g.scratch.Put(sc)
	sc.begin()
	consider := func(s uint32) {
		if g.state[s]&stateLive != 0 && (f.Match == nil || f.Match(s)) {
			pushBounded(&sc.top, scored{s, g.distTo(q, s)}, k)
		}
	}
	if f.Within != nil {
		f.Within(func(s uint32) bool { consider(s); return true })
	} else {
		for s := range g.state {
			consider(uint32(s))
		}
	}
	return g.results(sc)
}

func (g *Index[T]) results(sc *scratch) []Result {
	slices.SortFunc(sc.top, byDistance)
	out := make([]Result, len(sc.top))
	for i, r := range sc.top {
		out[i] = Result{Key: g.keys[r.slot], Distance: g.space.metric.reported(r.dist)}
	}
	return out
}

// selectivity is how much of the index passes a filter.
type selectivity struct {
	items float64 // fraction of items
	nodes float64 // fraction of graph nodes with at least one passing item
	slow  float64 // fraction of items that are slow to check
}

// sample estimates a filter's selectivity from n slots. The fractions that pass are never 0,
// only too small for the sample to see.
func (g *Index[T]) sample(n int, f Filter) selectivity {
	var items, itemHits, nodes, nodeHits, slow float64
	for i := range uint32(n) {
		// Multiplying by 2^32/phi spreads the samples evenly without favoring any stride.
		s := uint32(uint64(i*0x9E3779B1) * uint64(len(g.state)) >> 32)
		st := g.state[s]
		hit := false
		if st&stateLive != 0 {
			items++
			if hit = f.Match(s); hit {
				itemHits++
			}
			if f.Slow != nil && f.Slow(s) {
				slow++
			}
		}
		if st&stateChild != 0 || !g.linkable(s) {
			continue
		}
		nodes++
		if hit || st&stateGroup != 0 && slices.ContainsFunc(g.groups[s].members, f.Match) {
			nodeHits++
		}
	}
	return selectivity{
		items: max(itemHits, 0.5) / max(items, 1),
		nodes: max(nodeHits, 0.5) / max(nodes, 1),
		slow:  slow / max(items, 1),
	}
}

// The heaps below are plain slices: container/heap would cost an interface call per compare.

func pushMin(h *[]scored, x scored) {
	a := append(*h, x)
	i := len(a) - 1
	for i > 0 {
		p := (i - 1) / 2
		if a[p].dist <= x.dist {
			break
		}
		a[i] = a[p]
		i = p
	}
	a[i] = x
	*h = a
}

func popMin(h *[]scored) scored {
	a := *h
	out, x := a[0], a[len(a)-1]
	a = a[:len(a)-1]
	i := 0
	for {
		c := 2*i + 1
		if c >= len(a) {
			break
		}
		if c+1 < len(a) && a[c+1].dist < a[c].dist {
			c++
		}
		if a[c].dist >= x.dist {
			break
		}
		a[i] = a[c]
		i = c
	}
	if len(a) > 0 {
		a[i] = x
	}
	*h = a
	return out
}

// pushBounded adds x to a max-heap that keeps the n smallest.
func pushBounded(h *[]scored, x scored, n int) {
	a := *h
	if len(a) < n {
		a = append(a, x)
		i := len(a) - 1
		for i > 0 {
			p := (i - 1) / 2
			if a[p].dist >= x.dist {
				break
			}
			a[i] = a[p]
			i = p
		}
		a[i] = x
		*h = a
		return
	}
	if x.dist >= a[0].dist {
		return
	}
	i := 0
	for {
		c := 2*i + 1
		if c >= len(a) {
			break
		}
		if c+1 < len(a) && a[c+1].dist > a[c].dist {
			c++
		}
		if a[c].dist <= x.dist {
			break
		}
		a[i] = a[c]
		i = c
	}
	a[i] = x
}
