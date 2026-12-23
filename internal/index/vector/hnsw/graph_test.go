package hnsw

import (
	"bytes"
	"fmt"
	"maps"
	"math"
	"math/rand"
	"slices"
	"sync"
	"testing"
)

// clustered draws a vector near one of 40 fixed centers, which is closer to real embeddings
// than uniform noise.
func clustered[T Elem](r *rand.Rand, dims int) []T {
	center := rand.New(rand.NewSource(int64(r.Intn(40))))
	v := make([]T, dims)
	for i := range v {
		v[i] = T(center.Float64()*120 - 60 + r.NormFloat64()*15)
	}
	return v
}

func nudge[T Elem](r *rand.Rand, v []T, by float64) []T {
	out := slices.Clone(v)
	for i := range out {
		out[i] += T(math.Round(r.NormFloat64() * by))
	}
	return out
}

// nearest is the reference: an exact search over a plain map.
func nearest[T Elem](g *Index[T], vecs map[uint64][]T, q []T, k int, keep func(uint64) bool) []Result {
	var all []Result
	for key, v := range vecs {
		if keep == nil || keep(key) {
			all = append(all, Result{key, g.Distance(q, v)})
		}
	}
	slices.SortFunc(all, func(a, b Result) int {
		if a.Distance != b.Distance {
			if a.Distance < b.Distance {
				return -1
			}
			return 1
		}
		return int(int64(a.Key) - int64(b.Key))
	})
	return all[:min(k, len(all))]
}

// hits counts results as near as the k-th true neighbor, so that ties count.
func hits(got, want []Result) int {
	n := 0
	for _, r := range got {
		if len(want) > 0 && r.Distance <= want[len(want)-1].Distance+1e-5 {
			n++
		}
	}
	return n
}

// check verifies the index's structure.
func check[T Elem](t *testing.T, g *Index[T], vecs map[uint64][]T) {
	t.Helper()
	if g.Len() != len(vecs) {
		t.Fatalf("len = %d, want %d", g.Len(), len(vecs))
	}
	for key, v := range vecs {
		if got, ok := g.Lookup(key); !ok || !slices.Equal(got, v) {
			t.Fatalf("key %d holds %v, want %v", key, got, v)
		}
	}
	free := map[uint32]bool{}
	for _, s := range g.free {
		if free[s] || g.state[s] != 0 {
			t.Fatalf("free slot %d is in use or listed twice", s)
		}
		free[s] = true
	}
	live, nodes, dead, members := 0, 0, 0, 0
	for i, st := range g.state {
		s := uint32(i)
		if st&stateUsed == 0 {
			if !free[s] {
				t.Fatalf("slot %d is lost", s)
			}
			continue
		}
		if st&stateLive != 0 {
			live++
			if g.slots[g.keys[s]] != s {
				t.Fatalf("slot %d: key %d maps elsewhere", s, g.keys[s])
			}
		}
		if st&stateChild != 0 {
			gr := g.groups[g.parent[s]]
			if gr == nil || !slices.Contains(gr.members, s) || st&stateLive == 0 {
				t.Fatalf("slot %d is not in its group", s)
			}
			if d := root(g.between(s, g.parent[s])); d > gr.radius+1e-3 {
				t.Fatalf("slot %d is %v from its node, radius %v", s, d, gr.radius)
			}
			continue
		}
		nodes++
		if !g.linkable(s) {
			dead++
		}
		if gr := g.groups[s]; (gr != nil) != (st&stateGroup != 0) || gr != nil && len(gr.members) == 0 {
			t.Fatalf("slot %d: group and state disagree", s)
		} else if gr != nil {
			members += len(gr.members)
		}
		for l := range g.level(s) + 1 {
			links := g.links(s, l)
			for i, x := range links {
				if x == s || g.state[x]&stateUsed == 0 || g.state[x]&stateChild != 0 || g.level(x) < l || slices.Contains(links[:i], x) {
					t.Fatalf("slot %d layer %d: bad link to %d", s, l, x)
				}
			}
		}
	}
	if live != len(g.slots) || nodes != g.nodes || dead != g.dead || live != nodes-dead+members-ghosts(g) {
		t.Fatalf("live=%d nodes=%d/%d dead=%d/%d members=%d", live, nodes, g.nodes, dead, g.dead, members)
	}
	if len(g.slots) > 0 && (g.state[g.entry]&stateUsed == 0 || g.level(g.entry) != g.maxLevel) {
		t.Fatalf("bad entry point %d", g.entry)
	}
}

// ghosts counts deleted nodes that stay because their group has members.
func ghosts[T Elem](g *Index[T]) int {
	n := 0
	for _, st := range g.state {
		if st&(stateLive|stateGroup) == stateGroup {
			n++
		}
	}
	return n
}

func roundTrip[T Elem](t *testing.T, g *Index[T]) *Index[T] {
	t.Helper()
	a, b, err := ReadSnapshot(bytes.NewReader(snapshotOf(t, g)))
	if err != nil {
		t.Fatal(err)
	}
	var out any = a
	if b != nil {
		out = b
	}
	g2 := out.(*Index[T])
	g2.EfConstruction, g2.EfSearch, g2.Rng = g.EfConstruction, g.EfSearch, g.Rng
	return g2
}

func TestDistances(t *testing.T) {
	r := rand.New(rand.NewSource(1))
	for dims := 1; dims < 20; dims++ {
		a, b := make([]float32, dims), make([]float32, dims)
		a8, b8 := make([]int8, dims), make([]int8, dims)
		var dot, na, nb, sq, dot8, na8, nb8, sq8 float64
		for i := range a {
			a[i], b[i] = float32(r.NormFloat64()), float32(r.NormFloat64())
			a8[i], b8[i] = int8(r.Intn(256)-128), int8(r.Intn(256)-128)
			x, y := float64(a[i]), float64(b[i])
			dot, na, nb, sq = dot+x*y, na+x*x, nb+y*y, sq+(x-y)*(x-y)
			x, y = float64(a8[i]), float64(b8[i])
			dot8, na8, nb8, sq8 = dot8+x*y, na8+x*x, nb8+y*y, sq8+(x-y)*(x-y)
		}
		for _, c := range []struct {
			name string
			got  float32
			want float64
		}{
			{"CosineFloat32", CosineFloat32(a, b), 1 - dot/math.Sqrt(na*nb)},
			{"EuclideanFloat32", EuclideanFloat32(a, b), math.Sqrt(sq)},
			{"CosineDistance", CosineDistance(a8, b8), 1 - dot8/math.Sqrt(na8*nb8)},
			{"EuclideanDistance", EuclideanDistance(a8, b8), math.Sqrt(sq8)},
		} {
			if math.Abs(float64(c.got)-c.want) > 1e-4*(1+c.want) {
				t.Errorf("dims %d: %s = %v, want %v", dims, c.name, c.got, c.want)
			}
		}
	}
	if d := CosineDistance([]int8{0, 0}, []int8{1, 2}); d != 1 {
		t.Errorf("cosine distance to a zero vector = %v, want 1", d)
	}
	long := make([]int8, 100_000)
	for i := range long {
		long[i] = -128
	}
	if d := CosineDistance(long, long); math.Abs(float64(d)) > 1e-5 {
		t.Errorf("a long vector is %v from itself", d)
	}
}

// Random adds, replacements, and deletes keep the structure sound, scans exact, and walks
// accurate, with a snapshot round trip now and then.
func TestChurn(t *testing.T) {
	t.Run("int8 cosine", func(t *testing.T) { churn[int8](t, MetricCosine) })
	t.Run("int8 l2", func(t *testing.T) { churn[int8](t, MetricL2) })
	t.Run("float32 cosine", func(t *testing.T) { churn[float32](t, MetricCosine) })
	t.Run("float32 l2", func(t *testing.T) { churn[float32](t, MetricL2) })
}

func churn[T Elem](t *testing.T, m Metric) {
	const dims, keys = 12, 1000
	for seed := range int64(2) {
		r := rand.New(rand.NewSource(seed))
		g := New[T](m)
		g.Rng, g.M, g.EfConstruction = r, 8, 60
		vecs := map[uint64][]T{}
		found, wanted := 0, 0
		for step := range 4500 {
			// The second third mostly deletes, so dead nodes pile up and get swept.
			deletes := []int{2, 7, 3}[step/1500]
			key := uint64(r.Intn(keys))
			if r.Intn(10) < deletes {
				_, had := vecs[key]
				if g.Delete(key) != had {
					t.Fatalf("delete(%d) reported %v", key, !had)
				}
				delete(vecs, key)
			} else {
				v := clustered[T](r, dims)
				if old, ok := vecs[uint64(r.Intn(keys))]; ok && r.Intn(2) == 0 {
					v = nudge(r, old, float64(r.Intn(2)))
				}
				g.Add(Node[T]{key, v})
				vecs[key] = slices.Clone(v)
			}
			if step%300 != 299 {
				continue
			}
			check(t, g, vecs)
			if r.Intn(3) == 0 {
				g = roundTrip(t, g)
				check(t, g, vecs)
			}
			for range 10 {
				q := clustered[T](r, dims)
				odd := func(key uint64) bool { return key%2 == 1 }
				match := func(s uint32) bool { return odd(g.Key(s)) }
				want := nearest(g, vecs, q, 10, odd)
				if got := g.scan(q, 10, Filter{Match: match}); hits(got, want) != len(want) || len(got) != len(want) {
					t.Fatalf("scan = %v, want %v", got, want)
				}
				got, _ := g.walk(q, 10, match, math.MaxInt)
				found, wanted = found+hits(got, want), wanted+len(want)
			}
		}
		if recall := float64(found) / float64(wanted); recall < 0.98 {
			t.Errorf("seed %d: recall under churn = %.3f", seed, recall)
		}
		for _, key := range slices.Collect(maps.Keys(vecs)) {
			g.Delete(key)
		}
		if g.Len() != 0 || g.Slots() != 0 || g.Dims() != 0 || g.Search(make([]T, dims), 5, Filter{}) != nil {
			t.Fatal("emptying the index left something behind")
		}
	}
}

// Dead nodes must be reclaimed, or an index with steady turnover grows forever.
func TestSlotsAreReused(t *testing.T) {
	r := rand.New(rand.NewSource(5))
	g := NewGraph()
	g.Rng, g.EfConstruction = r, 20
	for key := range uint64(8000) {
		g.Add(MakeNode(key, clustered[int8](r, 16)))
		if key >= 1000 {
			g.Delete(key - 1000)
		}
	}
	if g.Len() != 1000 || g.Slots() > 1600 {
		t.Fatalf("len=%d slots=%d", g.Len(), g.Slots())
	}
}

// Many revisions of one fact share a node, and a search for the valid one finds it.
func TestRevisionsShareANode(t *testing.T) {
	const facts, revisions, dims = 400, 25, 32
	r := rand.New(rand.NewSource(3))
	g := New[float32](MetricL2)
	g.Rng = r
	base := make([][]float32, facts)
	for i := range base {
		base[i] = clustered[float32](r, dims)
	}
	vecs := map[uint64][]float32{}
	for rev := range uint64(revisions) {
		for i, v := range base {
			key := rev*facts + uint64(i)
			vecs[key] = nudge(r, v, 0.6)
			g.Add(MakeFloatNode(key, vecs[key]))
		}
	}
	check(t, g, vecs)
	if n := g.Nodes(); n > facts*11/10 {
		t.Errorf("%d facts use %d graph nodes", facts, n)
	}
	last := func(key uint64) bool { return key/facts == revisions-1 }
	found := 0
	for range 100 {
		q := clustered[float32](r, dims)
		got, ok := g.walk(q, 10, func(s uint32) bool { return last(g.Key(s)) }, math.MaxInt)
		if !ok {
			t.Fatal("the walk ran dry")
		}
		found += hits(got, nearest(g, vecs, q, 10, last))
	}
	if found < 990 {
		t.Errorf("recall over the latest revisions = %.3f", float64(found)/1000)
	}
}

// With NoGroups every revision has its own node, and answers stay right.
func TestNoGroups(t *testing.T) {
	const facts, revisions, dims = 300, 10, 16
	r := rand.New(rand.NewSource(4))
	g := New[float32](MetricL2)
	g.Rng, g.NoGroups = r, true
	vecs := map[uint64][]float32{}
	for i := range uint64(facts) {
		v := clustered[float32](r, dims)
		for rev := range uint64(revisions) {
			key := rev*facts + i
			vecs[key] = v // exact copies group first, so they are the strictest case
			if rev%2 == 1 {
				vecs[key] = nudge(r, v, 0.6)
			}
			g.Add(MakeFloatNode(key, vecs[key]))
		}
	}
	if g.Nodes() != g.Len() || g.Len() != facts*revisions {
		t.Errorf("%d nodes for %d keys, want one each", g.Nodes(), g.Len())
	}
	last := func(key uint64) bool { return key/facts == revisions-1 }
	found := 0
	for range 100 {
		q := clustered[float32](r, dims)
		got := g.Search(q, 10, Filter{Match: func(s uint32) bool { return last(g.Key(s)) }})
		for _, h := range got {
			if !last(h.Key) {
				t.Fatalf("key %d does not pass the filter", h.Key)
			}
		}
		found += hits(got, nearest(g, vecs, q, 10, last))
	}
	if found < 950 {
		t.Errorf("recall = %.3f", float64(found)/1000)
	}
}

// Groups are bounded, so thousands of copies of one vector stay cheap to search and delete.
func TestManyDuplicates(t *testing.T) {
	g := NewGraph()
	g.Rng, g.EfConstruction = rand.New(rand.NewSource(1)), 40
	vecs := map[uint64][]int8{}
	for key := range uint64(5000) {
		vecs[key] = []int8{1, 2, 3}
		g.Add(MakeNode(key, vecs[key]))
	}
	check(t, g, vecs)
	if n := g.Nodes(); n != 5 {
		t.Errorf("5000 copies use %d nodes, want 5", n)
	}
	if got := g.Search([]int8{1, 2, 3}, 10, Filter{}); len(got) != 10 || got[9].Distance > 1e-6 {
		t.Errorf("search = %v", got)
	}
}

// Whatever the filter, a search returns k items when k match, and few matches means exact.
func TestFilters(t *testing.T) {
	const n, dims = 8000, 8
	r := rand.New(rand.NewSource(9))
	g := NewGraph()
	g.Rng, g.EfConstruction = r, 60
	vecs := map[uint64][]int8{}
	for key := range uint64(n) {
		vecs[key] = clustered[int8](r, dims)
		g.Add(MakeNode(key, vecs[key]))
	}
	for name, keep := range map[string]func(uint64) bool{
		"all":     func(uint64) bool { return true },
		"half":    func(key uint64) bool { return key%2 == 0 },
		"1%":      func(key uint64) bool { return key%100 == 7 },
		"0.1%":    func(key uint64) bool { return key%1000 == 7 },
		"four":    func(key uint64) bool { return key < 4 },
		"none":    func(uint64) bool { return false },
		"one far": func(key uint64) bool { return vecs[key][0] > 50 },
	} {
		var matching []uint32
		for key := range vecs {
			if s, _ := g.Slot(key); keep(key) {
				matching = append(matching, s)
			}
		}
		match := func(s uint32) bool { return keep(g.Key(s)) }
		for how, f := range map[string]Filter{
			"match":  {Match: match},
			"within": {Match: match, Within: slices.Values(matching), Size: len(matching)},
		} {
			found, wanted := 0, 0
			for range 50 {
				q := clustered[int8](r, dims)
				want := nearest(g, vecs, q, 10, keep)
				got := g.Search(q, 10, f)
				if len(got) != len(want) {
					t.Fatalf("%s/%s: %d results, want %d", name, how, len(got), len(want))
				}
				for _, res := range got {
					if !keep(res.Key) {
						t.Fatalf("%s/%s: returned %d", name, how, res.Key)
					}
				}
				found, wanted = found+hits(got, want), wanted+len(want)
			}
			if min := 0.98; float64(found) < min*float64(wanted) {
				t.Errorf("%s/%s: recall %d/%d", name, how, found, wanted)
			}
			if len(matching) <= n/100 && found != wanted {
				t.Errorf("%s/%s: want exact results, got %d/%d", name, how, found, wanted)
			}
		}
	}
}

func TestConcurrentSearches(t *testing.T) {
	r := rand.New(rand.NewSource(4))
	g := NewGraph()
	g.Rng, g.EfConstruction = r, 40
	for key := range uint64(3000) {
		g.Add(MakeNode(key, clustered[int8](r, 16)))
	}
	queries := make([][]int8, 50)
	want := make([]string, len(queries))
	for i := range queries {
		queries[i] = clustered[int8](r, 16)
		want[i] = fmt.Sprint(g.Search(queries[i], 5, Filter{}))
	}
	var wg sync.WaitGroup
	for range 8 {
		wg.Go(func() {
			for i, q := range queries {
				if got := fmt.Sprint(g.Search(q, 5, Filter{})); got != want[i] {
					t.Errorf("query %d: %s, want %s", i, got, want[i])
				}
			}
		})
	}
	wg.Wait()
}

// The planner's estimates must pick the route that measured faster. The cases are SIFT vectors
// with 1M rows and ef_search 64, timed with both routes forced.
func TestRouteChoice(t *testing.T) {
	const rows = 1_000_000
	for _, c := range []struct {
		name                                     string
		dims                                     int
		candidates, perCandidate, matches, nodes float64
		walk                                     bool
	}{
		{"no filter", 128, rows, matchCost, rows, 1, true},
		{"now, 5 revisions", 128, rows, matchCost, rows / 5, 0.38, true},
		{"now, 20 revisions", 128, rows, matchCost, rows / 20, 0.12, true},
		// Few rows are current, and checking the rest is cheap next to walking past them.
		{"now, 50 revisions", 128, rows, matchCost, rows / 50, 0.052, false},
		// As many match, but finding the past version of each makes a scan slower than a walk.
		{"as_of the past, 50 revisions", 128, rows, matchCost + 0.02*lookupCost, rows / 50, 0.044, true},
		{"one tenant of 100", 128, rows / 100, lookupCost, rows / 100, 0.01, false},
		{"one tenant of 3", 128, rows / 3, lookupCost, rows / 3, 0.31, true},
	} {
		got := routeCosts(c.dims, 64, c.candidates, c.perCandidate, c.matches, c.nodes)
		if walk := got.walk < got.scan; walk != c.walk {
			t.Errorf("%s: walk = %v (walk %.0f, scan %.0f), want %v", c.name, walk, got.walk, got.scan, c.walk)
		}
	}
}
