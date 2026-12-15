package hnsw

import (
	"math/rand"
	"testing"
)

func randVec(rng *rand.Rand, dim int) []int8 {
	v := make([]int8, dim)
	for i := range v {
		v[i] = int8(rng.Intn(256) - 128)
	}
	return v
}

func TestAddSearchRoundTrip(t *testing.T) {
	rng := rand.New(rand.NewSource(1))
	g := NewGraph()
	g.Rng = rng
	const dim = 16
	target := randVec(rng, dim)
	g.Add(MakeNode(1, randVec(rng, dim)))
	for id := uint64(2); id <= 500; id++ {
		g.Add(MakeNode(id, randVec(rng, dim)))
	}
	g.Add(MakeNode(501, append([]int8(nil), target...)))

	got := g.Search(target, 5)
	if len(got) < 1 {
		t.Fatal("expected results")
	}
	found := false
	for _, n := range got {
		if n.Key == 501 {
			found = true
			break
		}
	}
	if !found {
		t.Fatalf("nearest set should include exact match 501, got keys %+v", got)
	}
}

func TestSearchFilteredSkipsInvalid(t *testing.T) {
	rng := rand.New(rand.NewSource(42))
	g := NewGraph()
	g.Rng = rng
	const dim = 8
	q := randVec(rng, dim)
	// 100 random vectors
	for id := uint64(1); id <= 100; id++ {
		g.Add(MakeNode(id, randVec(rng, dim)))
	}
	// 10 "invalid" — filter rejects
	for id := uint64(101); id <= 110; id++ {
		g.Add(MakeNode(id, randVec(rng, dim)))
	}

	filter := func(id uint64) bool {
		return id <= 100
	}
	all := g.SearchWithDistance(q, 20)
	filtered := g.SearchFiltered(q, 20, filter)
	for _, r := range filtered {
		if r.Key > 100 {
			t.Fatalf("filtered result contains invalid id %d", r.Key)
		}
	}
	if len(filtered) > len(all) {
		t.Fatalf("filtered longer than unfiltered")
	}
}

// func TestExportImportRoundTrip(t *testing.T) {
// 	rng := rand.New(rand.NewSource(99))
// 	g := NewGraph()
// 	g.Rng = rng
// 	const dim = 32
// 	for id := uint64(1); id <= 50; id++ {
// 		g.Add(MakeNode(id, randVec(rng, dim)))
// 	}
// 	var buf bytes.Buffer
// 	if err := g.Export(&buf); err != nil {
// 		t.Fatal(err)
// 	}
// 	g2, err := Import(&buf)
// 	if err != nil {
// 		t.Fatal(err)
// 	}
// 	if g2.Len() != g.Len() {
// 		t.Fatalf("len %d vs %d", g2.Len(), g.Len())
// 	}
// 	if g2.Dims() != dim {
// 		t.Fatalf("dims %d", g2.Dims())
// 	}
// }

func TestDelete(t *testing.T) {
	g := NewGraph()
	g.Rng = rand.New(rand.NewSource(0))
	v := []int8{1, 2, 3}
	g.Add(MakeNode(1, v))
	if !g.Delete(1) {
		t.Fatal("delete")
	}
	if g.Len() != 0 {
		t.Fatalf("len %d", g.Len())
	}
}

func TestDeleteThenSearchStable(t *testing.T) {
	rng := rand.New(rand.NewSource(7))
	g := NewGraph()
	g.Rng = rng
	const n, dim = 2000, 32
	for id := uint64(1); id <= n; id++ {
		g.Add(MakeNode(id, randVec(rng, dim)))
	}
	for _, id := range rng.Perm(n)[:600] {
		g.Delete(uint64(id + 1))
	}
	if g.Len() != n-600 {
		t.Fatalf("len=%d want %d", g.Len(), n-600)
	}
	for i := 0; i < 2000; i++ {
		got := g.Search(randVec(rng, dim), 10)
		if len(got) == 0 {
			t.Fatalf("search %d returned no results with %d nodes left", i, g.Len())
		}
	}
	// Re-insert over deleted IDs (CloseEdge path) must also stay stable.
	for id := uint64(1); id <= 200; id++ {
		g.Add(MakeNode(id, randVec(rng, dim)))
	}
	for i := 0; i < 500; i++ {
		_ = g.Search(randVec(rng, dim), 10)
	}
}

func TestFloatDeleteThenSearchStable(t *testing.T) {
	rng := rand.New(rand.NewSource(11))
	g := NewFloatGraph()
	g.Rng = rng
	const n, dim = 1500, 16
	randF := func() []float32 {
		v := make([]float32, dim)
		for i := range v {
			v[i] = rng.Float32()*2 - 1
		}
		return v
	}
	for id := uint64(1); id <= n; id++ {
		g.Add(MakeFloatNode(id, randF()))
	}
	for _, id := range rng.Perm(int(n))[:400] {
		g.Delete(uint64(id + 1))
	}
	for i := 0; i < 1000; i++ {
		got := g.SearchFiltered(randF(), 10, nil)
		if len(got) == 0 {
			t.Fatalf("float search %d empty", i)
		}
	}
	for id := uint64(1); id <= 100; id++ {
		g.Add(MakeFloatNode(id, randF()))
	}
}
