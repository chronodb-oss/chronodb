package vector

import (
	"bytes"
	"math/rand"
	"slices"
	"testing"

	"github.com/RoaringBitmap/roaring"
	"github.com/chronodb-oss/chronodb/internal/core"
	"github.com/chronodb-oss/chronodb/internal/index/vector/hnsw"
)

// The index must agree with a plain list of versions about who is visible in a view, at a size
// where searches walk the graph instead of scanning.
func TestViewsMatchVersionList(t *testing.T) {
	const edges, dims, k = 6000, 8, 10
	r := rand.New(rand.NewSource(1))
	cfg := DefaultConfig()
	cfg.EfConstruction, cfg.EfSearch = 80, 40
	ix := NewTemporalVectorIndexFromConfig(cfg)

	versions := map[uint64][]*core.Edge{} // oldest first; a nil vector means retracted
	write := func(e *core.Edge) {
		var prev *core.Edge
		if vs := versions[e.ID]; len(vs) > 0 {
			prev = vs[len(vs)-1]
		}
		versions[e.ID] = append(versions[e.ID], e)
		if e.Vector == nil {
			ix.Retract(prev, e.CommitT)
		} else if err := ix.Apply(e, prev); err != nil {
			t.Fatal(err)
		}
	}
	randVec := func() []int8 {
		v := make([]int8, dims)
		for i := range v {
			v[i] = int8(r.Intn(201) - 100)
		}
		return v
	}
	commit := int64(0)
	for id := range uint64(edges) {
		commit++
		from := int64(r.Intn(50))
		write(&core.Edge{ID: id, Vector: randVec(), CommitT: commit, ValidFrom: from, ValidTo: core.CurrentValidTo, AttrIDs: []uint32{uint32(id % 3)}})
	}
	for range 3000 {
		id := uint64(r.Intn(edges))
		last := versions[id][len(versions[id])-1]
		if last.Vector == nil {
			continue
		}
		commit++
		next := *last
		next.CommitT = commit
		switch r.Intn(10) {
		case 0:
			next.Vector = nil
		case 1, 2:
			next.Vector = randVec()
		default:
			next.ValidTo = next.ValidFrom + 1 + int64(r.Intn(60))
		}
		write(&next)
	}

	verify := func(ix *TemporalVectorIndex, asOfs []int64) {
		t.Helper()
		found, wanted := 0, 0
		for range 150 {
			v := View{ValidAt: int64(r.Intn(80)), AsOf: asOfs[r.Intn(len(asOfs))]}
			if r.Intn(4) == 0 {
				v.ValidAt = NoTemporalFilter
			}
			if r.Intn(2) == 0 {
				v.Tags, v.Members = []uint32{uint32(r.Intn(3))}, roaring.New()
			}
			visible := map[uint64][]int8{}
			for id, vs := range versions {
				cur := vs[len(vs)-1]
				if v.Members != nil && cur.Vector != nil && slices.Contains(cur.AttrIDs, v.Tags[0]) {
					v.Members.Add(uint32(id))
				}
				for i := len(vs) - 1; i >= 0; i-- {
					e := vs[i]
					if v.AsOf != 0 && e.CommitT > v.AsOf {
						continue
					}
					if e.Vector != nil && (v.ValidAt == NoTemporalFilter || core.ValidAt(e.ValidFrom, e.ValidTo, v.ValidAt)) &&
						(v.Tags == nil || slices.Contains(e.AttrIDs, v.Tags[0])) {
						visible[id] = e.Vector
					}
					break
				}
			}
			q := DequantizeSQ8(randVec())
			got, err := ix.SearchView(q, k, v)
			if err != nil {
				t.Fatal(err)
			}
			want := topK{k: k}
			for id, vec := range visible {
				want.add(id, hnsw.CosineDistance(QuantizeSQ8(q), vec))
			}
			if len(got) != len(want.best) {
				t.Fatalf("%+v: %d results, want %d", v, len(got), len(want.best))
			}
			for _, res := range got {
				vec, ok := visible[res.ID]
				if !ok {
					t.Fatalf("%+v: edge %d is not visible", v, res.ID)
				}
				if d := hnsw.CosineDistance(QuantizeSQ8(q), vec); d != res.Distance {
					t.Fatalf("%+v: edge %d at %v, want %v", v, res.ID, res.Distance, d)
				}
				if res.Distance <= want.best[len(want.best)-1].Distance {
					found++
				}
			}
			wanted += len(want.best)
		}
		if recall := float64(found) / float64(wanted); recall < 0.95 {
			t.Errorf("recall = %.3f", recall)
		}
	}
	verify(ix, []int64{0, 0, 2000, edges, edges + 500, commit})

	// Reloading from a snapshot and the current versions gives the same answers.
	var buf bytes.Buffer
	if err := ix.ExportSnapshot(&buf); err != nil {
		t.Fatal(err)
	}
	loaded := NewTemporalVectorIndexFromConfig(cfg)
	if err := loaded.ImportSnapshot(&buf); err != nil {
		t.Fatal(err)
	}
	for _, vs := range versions {
		if cur := vs[len(vs)-1]; cur.Vector != nil {
			if err := loaded.Add(cur); err != nil {
				t.Fatal(err)
			}
		}
	}
	verify(loaded, []int64{0})
}
