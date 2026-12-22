package server_test

import (
	"context"
	"io"
	"math/rand"
	"sync"
	"testing"

	chronodbv1 "github.com/chronodb-oss/chronodb/gen/go/chronodb/v1"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

func drain[T any](t *testing.T, recv func() (*T, error)) {
	t.Helper()
	for {
		if _, err := recv(); err == io.EOF {
			return
		} else if err != nil {
			t.Fatal(err)
		}
	}
}

// Restoring a snapshot taken before a close must not bring the closed edge back as current.
func TestRestoreSnapshotKeepsCloses(t *testing.T) {
	h := startHarness(t, t.TempDir())
	defer h.stop()
	ctx := context.Background()
	q := []float32{1, 0, 0, 0}
	ids, err := h.ingest(ctx, &chronodbv1.Edge{Vector: q, ValidFrom: 100})
	if err != nil {
		t.Fatal(err)
	}
	ex, err := h.cli.ExportSnapshot(ctx, &chronodbv1.ExportSnapshotRequest{DestinationPath: "before.snap"})
	if err != nil {
		t.Fatal(err)
	}
	drain(t, ex.Recv)
	if _, err := h.cli.CloseEdge(ctx, &chronodbv1.CloseEdgeRequest{Id: ids[0], ValidTo: 200}); err != nil {
		t.Fatal(err)
	}
	re, err := h.cli.RestoreSnapshot(ctx, &chronodbv1.RestoreSnapshotRequest{SourcePath: "before.snap"})
	if err != nil {
		t.Fatal(err)
	}
	drain(t, re.Recv)
	res, err := h.cli.Search(ctx, &chronodbv1.SearchRequest{QueryVector: q, K: 5, ValidAt: 300})
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Results) != 0 {
		t.Errorf("edge closed at 200 is returned at valid_at=300 after restore: %v", res.Results)
	}
}

// Closes racing deletes must never resurrect a deleted edge.
func TestCloseRacingDeleteNeverResurrects(t *testing.T) {
	h := startHarness(t, t.TempDir())
	defer h.stop()
	ctx := context.Background()
	r := rand.New(rand.NewSource(1))
	const n = 300
	batch := make([]*chronodbv1.Edge, n)
	for i := range batch {
		batch[i] = &chronodbv1.Edge{Vector: randF32(r, 8), ValidFrom: 100}
	}
	ids, err := h.ingest(ctx, batch...)
	if err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	for _, id := range ids {
		wg.Add(2)
		go func() {
			defer wg.Done()
			_, err := h.cli.CloseEdge(ctx, &chronodbv1.CloseEdgeRequest{Id: id, ValidTo: 200})
			if c := status.Code(err); c != codes.OK && c != codes.NotFound {
				t.Errorf("close %d: %v", id, err)
			}
		}()
		go func() {
			defer wg.Done()
			if _, err := h.cli.Delete(ctx, &chronodbv1.DeleteRequest{Ids: []uint64{id}}); err != nil {
				t.Errorf("delete %d: %v", id, err)
			}
		}()
	}
	wg.Wait()
	back := 0
	for _, id := range ids {
		if _, err := h.cli.GetEdge(ctx, &chronodbv1.GetEdgeRequest{Id: id}); status.Code(err) != codes.NotFound {
			back++
		}
	}
	if back != 0 {
		t.Errorf("%d of %d deleted edges came back", back, n)
	}
}

// A correction must change what the database says now without changing what it said before.
func TestAsOfAndHistoryOverGRPC(t *testing.T) {
	dir := t.TempDir()
	h := startHarness(t, dir)
	stop := func() { h.stop() }
	defer func() { stop() }()
	ctx := context.Background()
	q := []float32{1, 0, 0, 0}
	ids, err := h.ingest(ctx, &chronodbv1.Edge{Vector: q, ValidFrom: 100, Payload: []byte("Oslo"), Relation: "7", FromNode: 5, ToNode: 6})
	if err != nil {
		t.Fatal(err)
	}
	old := ids[0]
	first, err := h.cli.GetEdge(ctx, &chronodbv1.GetEdgeRequest{Id: old})
	if err != nil {
		t.Fatal(err)
	}
	before := first.Edge.CommitT

	sup, err := h.cli.SupersedeEdge(ctx, &chronodbv1.SupersedeEdgeRequest{
		Id: old, At: 200, Successor: &chronodbv1.Edge{Vector: q, Payload: []byte("Paris")},
	})
	if err != nil {
		t.Fatal(err)
	}
	next, err := h.cli.GetEdge(ctx, &chronodbv1.GetEdgeRequest{Id: sup.Id})
	if err != nil {
		t.Fatal(err)
	}
	if e := next.Edge; e.Relation != "7" || e.FromNode != 5 || e.ToNode != 6 || e.ValidFrom != 200 || e.CommitT != sup.CommitT {
		t.Errorf("successor did not inherit from the closed edge: %v", e)
	}

	search := func(validAt, asOf int64) string {
		t.Helper()
		res, err := h.cli.Search(ctx, &chronodbv1.SearchRequest{QueryVector: q, K: 5, ValidAt: validAt, AsOf: asOf})
		if err != nil {
			t.Fatal(err)
		}
		out := ""
		for _, r := range res.Results {
			out += string(r.Payload)
		}
		return out
	}
	check := func(when string) {
		t.Helper()
		for _, c := range []struct {
			validAt, asOf int64
			want          string
		}{
			{150, 0, "Oslo"}, {250, 0, "Paris"},
			{250, before, "Oslo"}, // not yet corrected at that time
			{250, before - 1, ""}, // not yet known at all
		} {
			if got := search(c.validAt, c.asOf); got != c.want {
				t.Errorf("%s: valid_at=%d as_of=%d returned %q, want %q", when, c.validAt, c.asOf, got, c.want)
			}
		}
		for asOf, want := range map[int64]int{0: 2, before: 1, before - 1: 0} {
			l, err := h.cli.ListEdges(ctx, &chronodbv1.ListEdgesRequest{AsOf: asOf})
			if err != nil {
				t.Fatal(err)
			}
			if len(l.Edges) != want {
				t.Errorf("%s: list as_of=%d has %d edges, want %d", when, asOf, len(l.Edges), want)
			}
		}
		hist, err := h.cli.GetHistory(ctx, &chronodbv1.GetHistoryRequest{Id: old})
		if err != nil {
			t.Fatal(err)
		}
		if v := hist.Versions; len(v) != 2 || v[0].CommitT != before || v[0].SupersededT != sup.CommitT ||
			v[1].ValidTo != 200 || v[1].SupersededT != 0 || string(v[0].Payload) != "Oslo" {
			t.Errorf("%s: history = %v", when, v)
		}
	}
	check("live")
	h.stop()
	h = startHarness(t, dir)
	stop = h.stop
	check("after reopen")

	// Retraction hides the edge now; erasure removes it from the past as well.
	if _, err := h.cli.Delete(ctx, &chronodbv1.DeleteRequest{Ids: []uint64{old}, KeepHistory: true}); err != nil {
		t.Fatal(err)
	}
	if now, then := search(150, 0), search(150, before); now != "" || then != "Oslo" {
		t.Errorf("after retraction: now=%q, as_of=%q", now, then)
	}
	if _, err := h.cli.Delete(ctx, &chronodbv1.DeleteRequest{Ids: []uint64{old}}); err != nil {
		t.Fatal(err)
	}
	if then := search(150, before); then != "" {
		t.Errorf("erased edge is still readable: %q", then)
	}

	_, err = h.cli.Search(ctx, &chronodbv1.SearchRequest{QueryVector: q, K: 5, AsOf: 1 << 62})
	if status.Code(err) != codes.InvalidArgument {
		t.Errorf("future as_of: %v, want InvalidArgument", err)
	}
	for _, at := range []int64{200, 100} { // at or before valid_from
		_, err = h.cli.SupersedeEdge(ctx, &chronodbv1.SupersedeEdgeRequest{Id: sup.Id, At: at, Successor: &chronodbv1.Edge{Vector: q}})
		if status.Code(err) != codes.InvalidArgument {
			t.Errorf("supersede at %d: %v, want InvalidArgument", at, err)
		}
	}
}
