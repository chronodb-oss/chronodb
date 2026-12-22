package server_test

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	chronodbv1 "github.com/chronodb-oss/chronodb/gen/go/chronodb/v1"
	"github.com/chronodb-oss/chronodb/internal/core"
	"github.com/chronodb-oss/chronodb/internal/storage/badger"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

func tag(k, v string) *chronodbv1.Tag { return &chronodbv1.Tag{Key: k, Value: v} }

func tagString(tags []*chronodbv1.Tag) string {
	var out []string
	for _, t := range tags {
		out = append(out, t.Key+"="+t.Value)
	}
	slices.Sort(out)
	return strings.Join(out, ",")
}

func walked(edges []*chronodbv1.TraversedEdge) string {
	var out []string
	for _, e := range edges {
		out = append(out, fmt.Sprintf("%s@%d", e.Edge.Payload, e.Hop))
	}
	slices.Sort(out)
	return strings.Join(out, " ")
}

func TestTagsOverGRPC(t *testing.T) {
	dir := t.TempDir()
	h := startHarness(t, dir)
	ctx := context.Background()
	q := []float32{1, 0, 0, 0}
	ids, err := h.ingest(ctx,
		&chronodbv1.Edge{Vector: q, ValidFrom: 100, Tags: []*chronodbv1.Tag{tag("user", "ann"), tag("kind", "job"), tag("kind", "job")}},
		&chronodbv1.Edge{Vector: q, ValidFrom: 100, Tags: []*chronodbv1.Tag{tag("user", "bob"), tag("kind", "job")}},
		&chronodbv1.Edge{Vector: q, ValidFrom: 100},
	)
	if err != nil {
		t.Fatal(err)
	}
	search := func(at, asOf int64, tags ...*chronodbv1.Tag) []uint64 {
		t.Helper()
		res, err := h.cli.Search(ctx, &chronodbv1.SearchRequest{QueryVector: q, K: 10, ValidAt: at, AsOf: asOf, Tags: tags})
		if err != nil {
			t.Fatal(err)
		}
		var got []uint64
		for _, r := range res.Results {
			got = append(got, r.Id)
		}
		slices.Sort(got)
		return got
	}
	check := func(what string, got []uint64, want ...uint64) {
		t.Helper()
		if !slices.Equal(got, want) {
			t.Errorf("%s: got %v, want %v", what, got, want)
		}
	}
	check("no filter", search(150, 0), ids...)
	check("one tag", search(150, 0, tag("kind", "job")), ids[0], ids[1])
	check("all tags must match", search(150, 0, tag("kind", "job"), tag("user", "ann")), ids[0])
	check("unknown value", search(150, 0, tag("kind", "hobby")))

	for _, key := range []string{"", "a:b"} {
		if _, err := h.ingest(ctx, &chronodbv1.Edge{Vector: q, Tags: []*chronodbv1.Tag{tag(key, "v")}}); status.Code(err) != codes.InvalidArgument {
			t.Errorf("ingest with tag key %q: %v", key, err)
		}
		if _, err := h.cli.Search(ctx, &chronodbv1.SearchRequest{QueryVector: q, K: 1, Tags: []*chronodbv1.Tag{tag(key, "v")}}); status.Code(err) != codes.InvalidArgument {
			t.Errorf("search with tag key %q: %v", key, err)
		}
	}

	// A successor keeps the tags unless it brings its own.
	supersede := func(id uint64, at int64, tags ...*chronodbv1.Tag) uint64 {
		t.Helper()
		res, err := h.cli.SupersedeEdge(ctx, &chronodbv1.SupersedeEdgeRequest{Id: id, At: at, Successor: &chronodbv1.Edge{Vector: q, Tags: tags}})
		if err != nil {
			t.Fatal(err)
		}
		return res.Id
	}
	kept := supersede(ids[0], 200)
	before := time.Now().UnixNano()
	moved := supersede(ids[1], 200, tag("user", "ann"))
	check("ann after the changes", search(250, 0, tag("user", "ann")), kept, moved)
	check("bob after the changes", search(250, 0, tag("user", "bob")))
	check("bob as believed before", search(250, before, tag("user", "bob")), ids[1])

	h.stop()
	h = startHarness(t, dir)
	defer h.stop()
	check("ann after reopening", search(250, 0, tag("user", "ann")), kept, moved)
	got, err := h.cli.GetEdge(ctx, &chronodbv1.GetEdgeRequest{Id: kept})
	if err != nil {
		t.Fatal(err)
	}
	if s := tagString(got.Edge.Tags); s != "kind=job,user=ann" {
		t.Errorf("tags after reopening: %s", s)
	}
}

func TestTraverse(t *testing.T) {
	h := startHarness(t, t.TempDir())
	defer h.stop()
	ctx := context.Background()
	v := []float32{0, 1, 0, 0}
	// 1001 works_at 1002, in 1003; 1004 knows 1001. The last edge has no endpoints.
	ids, err := h.ingest(ctx,
		&chronodbv1.Edge{Vector: []float32{1, 0, 0, 0}, ValidFrom: 100, FromNode: 1001, ToNode: 1002, Relation: "works_at", Payload: []byte("job")},
		&chronodbv1.Edge{Vector: v, ValidFrom: 100, FromNode: 1002, ToNode: 1003, Relation: "located_in", Payload: []byte("city")},
		&chronodbv1.Edge{Vector: v, ValidFrom: 100, FromNode: 1004, ToNode: 1001, Relation: "knows", Payload: []byte("friend")},
		&chronodbv1.Edge{Vector: v, ValidFrom: 100, Payload: []byte("loose")},
	)
	if err != nil {
		t.Fatal(err)
	}
	before := time.Now().UnixNano()
	if _, err := h.cli.SupersedeEdge(ctx, &chronodbv1.SupersedeEdgeRequest{Id: ids[0], At: 200,
		Successor: &chronodbv1.Edge{Vector: []float32{1, 0, 0, 0}, ToNode: 1005, Payload: []byte("newjob")}}); err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		name      string
		req       *chronodbv1.TraverseRequest
		want      string
		truncated bool
	}{
		{"now", &chronodbv1.TraverseRequest{StartNodes: []uint64{1001}, Depth: 2}, "newjob@1", false},
		{"then", &chronodbv1.TraverseRequest{StartNodes: []uint64{1001}, Depth: 2, ValidAt: 150}, "city@2 job@1", false},
		{"as believed then", &chronodbv1.TraverseRequest{StartNodes: []uint64{1001}, Depth: 2, ValidAt: 300, AsOf: before}, "city@2 job@1", false},
		{"depth defaults to 1", &chronodbv1.TraverseRequest{StartNodes: []uint64{1001}, ValidAt: 150}, "job@1", false},
		{"in", &chronodbv1.TraverseRequest{StartNodes: []uint64{1003}, Depth: 3, ValidAt: 150, Direction: chronodbv1.Direction_DIRECTION_IN}, "city@1 friend@3 job@2", false},
		{"both", &chronodbv1.TraverseRequest{StartNodes: []uint64{1001}, ValidAt: 150, Direction: chronodbv1.Direction_DIRECTION_BOTH}, "friend@1 job@1", false},
		{"relation", &chronodbv1.TraverseRequest{StartNodes: []uint64{1001}, ValidAt: 150, Direction: chronodbv1.Direction_DIRECTION_BOTH, Relations: []string{"knows", "unheard_of"}}, "friend@1", false},
		{"unknown relation", &chronodbv1.TraverseRequest{StartNodes: []uint64{1001}, ValidAt: 150, Relations: []string{"unheard_of"}}, "", false},
		{"limit", &chronodbv1.TraverseRequest{StartNodes: []uint64{1001}, Depth: 2, ValidAt: 150, Limit: 1}, "job@1", true},
		{"limit just met", &chronodbv1.TraverseRequest{StartNodes: []uint64{1001}, Depth: 2, ValidAt: 150, Limit: 2}, "city@2 job@1", false},
		{"no endpoints", &chronodbv1.TraverseRequest{StartNodes: []uint64{ids[3]}, ValidAt: 150}, "", false},
	} {
		res, err := h.cli.Traverse(ctx, c.req)
		if err != nil {
			t.Errorf("%s: %v", c.name, err)
			continue
		}
		if got := walked(res.Edges); got != c.want || res.Truncated != c.truncated {
			t.Errorf("%s: got %q truncated=%v, want %q %v", c.name, got, res.Truncated, c.want, c.truncated)
		}
		for _, e := range res.Edges {
			if len(e.Edge.Vector) != 0 {
				t.Errorf("%s: vector returned without being asked for", c.name)
			}
		}
	}
	res, err := h.cli.Traverse(ctx, &chronodbv1.TraverseRequest{StartNodes: []uint64{1001}, IncludeVectors: true})
	if err != nil || len(res.Edges) != 1 || len(res.Edges[0].Edge.Vector) != 4 || res.Edges[0].Edge.Relation != "works_at" {
		t.Errorf("with vectors: %v, %v", res, err)
	}
	future := time.Now().Add(time.Hour).UnixNano()
	for name, req := range map[string]*chronodbv1.TraverseRequest{
		"no start":       {},
		"zero start":     {StartNodes: []uint64{0}},
		"deep":           {StartNodes: []uint64{1}, Depth: 11},
		"big limit":      {StartNodes: []uint64{1}, Limit: 10_001},
		"negative as_of": {StartNodes: []uint64{1}, AsOf: -1},
		"future as_of":   {StartNodes: []uint64{1}, AsOf: future, Relations: []string{"unheard_of"}},
		"empty relation": {StartNodes: []uint64{1}, Relations: []string{""}},
		"direction":      {StartNodes: []uint64{1}, Direction: 9},
	} {
		if _, err := h.cli.Traverse(ctx, req); status.Code(err) != codes.InvalidArgument {
			t.Errorf("%s: %v", name, err)
		}
	}

	// Search can do the walk from its results in the same call.
	sr, err := h.cli.Search(ctx, &chronodbv1.SearchRequest{QueryVector: []float32{1, 0, 0, 0}, K: 1, ValidAt: 150, ExpandDepth: 1})
	if err != nil {
		t.Fatal(err)
	}
	if got := walked(sr.Expanded); got != "city@1 job@1" || sr.Results[0].Relation != "works_at" || sr.Results[0].ToNode != 1002 {
		t.Errorf("expanded search: %q, %v", got, sr.Results)
	}
	if _, err := h.cli.Search(ctx, &chronodbv1.SearchRequest{QueryVector: v, K: 1, ExpandDepth: 4}); status.Code(err) != codes.InvalidArgument {
		t.Errorf("expand_depth 4: %v", err)
	}
}

// A walk over large payloads must stop below the size a default client accepts.
func TestTraverseResponseSize(t *testing.T) {
	h := startHarness(t, t.TempDir())
	defer h.stop()
	ctx := context.Background()
	const n, size = 12, 500 << 10
	for i := range n {
		if _, err := h.ingest(ctx, &chronodbv1.Edge{Vector: []float32{1, 0, 0, 0}, ValidFrom: 100,
			FromNode: 5000, ToNode: uint64(6000 + i), Payload: make([]byte, size)}); err != nil {
			t.Fatal(err)
		}
	}
	res, err := h.cli.Traverse(ctx, &chronodbv1.TraverseRequest{StartNodes: []uint64{5000}})
	if err != nil {
		t.Fatal(err)
	}
	if !res.Truncated || len(res.Edges) == 0 || len(res.Edges) == n {
		t.Errorf("%d edges, truncated=%v", len(res.Edges), res.Truncated)
	}
}

// Edges from before relation names were recorded hold a number or a 16-bit hash of the name.
func TestRelationsOfOlderDatabases(t *testing.T) {
	const hashOfWorksAt = 1239
	dir := t.TempDir()
	store, err := badger.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	for i, rel := range []uint16{7, hashOfWorksAt} {
		if err := store.PutEdge(&core.Edge{ID: uint64(i + 1), Source: 1001, Target: uint64(2001 + i), Relation: rel,
			ValidFrom: 100, ValidTo: core.CurrentValidTo, CommitT: 1, Vector: []int8{1, 2, 3, 4}}); err != nil {
			t.Fatal(err)
		}
	}
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}
	h := startHarness(t, dir)
	defer h.stop()
	ctx := context.Background()
	relation := func(id uint64) string {
		t.Helper()
		res, err := h.cli.GetEdge(ctx, &chronodbv1.GetEdgeRequest{Id: id})
		if err != nil {
			t.Fatal(err)
		}
		return res.Edge.Relation
	}
	count := func(rel string) int {
		t.Helper()
		res, err := h.cli.Traverse(ctx, &chronodbv1.TraverseRequest{StartNodes: []uint64{1001}, Relations: []string{rel}})
		if err != nil {
			t.Fatal(err)
		}
		return len(res.Edges)
	}
	if a, b := relation(1), relation(2); a != "7" || b != fmt.Sprint(hashOfWorksAt) {
		t.Errorf("before any write: %q and %q", a, b)
	}
	if a, b := count("7"), count("works_at"); a != 1 || b != 1 {
		t.Errorf("old edges found by name: %d and %d, want 1 and 1", a, b)
	}
	if _, err := h.ingest(ctx, &chronodbv1.Edge{Vector: []float32{1, 0, 0, 0}, ValidFrom: 100, FromNode: 1001, ToNode: 3001, Relation: "works_at"}); err != nil {
		t.Fatal(err)
	}
	if a, b := relation(1), relation(2); a != "7" || b != "works_at" {
		t.Errorf("after writing works_at again: %q and %q", a, b)
	}
	if n := count("works_at"); n != 2 {
		t.Errorf("works_at has %d edges, want 2", n)
	}
	stats, err := h.cli.GetStats(ctx, &chronodbv1.GetStatsRequest{})
	if err != nil {
		t.Fatal(err)
	}
	if d := stats.RelationDistribution; d["works_at"] != 2 || d["7"] != 1 {
		t.Errorf("distribution %v", d)
	}
}
