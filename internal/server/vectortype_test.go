package server_test

import (
	"context"
	"io"
	"math"
	"os"
	"path/filepath"
	"slices"
	"testing"

	chronodbv1 "github.com/chronodb-oss/chronodb/gen/go/chronodb/v1"
	"github.com/chronodb-oss/chronodb/internal/engine"
	"github.com/chronodb-oss/chronodb/internal/index/vector"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

func newFloatDir(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	cfg := vector.DefaultConfig()
	cfg.Type = vector.HNSW_FLAT
	db, err := engine.OpenWithConfig(dir, cfg)
	if err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	return dir
}

// Over gRPC a float32 database returns vectors unchanged, through updates and restarts.
func TestFloat32Server(t *testing.T) {
	dir := newFloatDir(t)
	h := startHarness(t, dir)
	ctx := context.Background()
	// Out of [-1, 1] and closer together than SQ8 can tell apart.
	v1, v2, v3 := []float32{3, 0, 0, 0}, []float32{3, 0.003, 0, 0}, []float32{0, 3, 0.0001, 0}
	ids, err := h.ingest(ctx, &chronodbv1.Edge{Vector: v1, ValidFrom: 100}, &chronodbv1.Edge{Vector: v2, ValidFrom: 100})
	if err != nil {
		t.Fatal(err)
	}
	before, err := h.cli.GetEdge(ctx, &chronodbv1.GetEdgeRequest{Id: ids[1]})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := h.cli.SupersedeEdge(ctx, &chronodbv1.SupersedeEdgeRequest{
		Id: ids[1], At: 200, Successor: &chronodbv1.Edge{Vector: v3},
	}); err != nil {
		t.Fatal(err)
	}

	check := func(when string, q []float32, validAt, asOf int64, want []float32) {
		t.Helper()
		res, err := h.cli.Search(ctx, &chronodbv1.SearchRequest{QueryVector: q, K: 1, ValidAt: validAt, AsOf: asOf})
		if err != nil {
			t.Fatal(err)
		}
		if len(res.Results) != 1 {
			t.Fatalf("%s: %d results", when, len(res.Results))
		}
		e, err := h.cli.GetEdge(ctx, &chronodbv1.GetEdgeRequest{Id: res.Results[0].Id})
		if err != nil {
			t.Fatal(err)
		}
		if !slices.Equal(e.Edge.Vector, want) {
			t.Errorf("%s: nearest is %v, want %v", when, e.Edge.Vector, want)
		}
	}
	checkAll := func(when string) {
		t.Helper()
		check(when+", now", v3, 0, 0, v3)
		check(when+", valid earlier", v2, 150, 0, v2)
		check(when+", as of earlier", v2, 250, before.Edge.CommitT, v2)
	}
	checkAll("fresh")
	h.stop()

	h = startHarness(t, dir)
	checkAll("restarted")
	h.stop()

	if err := os.Remove(filepath.Join(dir, "hnsw.snap")); err != nil {
		t.Fatal(err)
	}
	h = startHarness(t, dir)
	defer h.stop()
	checkAll("restarted without a snapshot")
}

func TestRestoreRefusesSnapshotOfOtherType(t *testing.T) {
	ctx := context.Background()
	q := []float32{1, 0, 0, 0}
	dirs := []string{t.TempDir(), newFloatDir(t)}
	for _, dir := range dirs {
		h := startHarness(t, dir)
		if _, err := h.ingest(ctx, &chronodbv1.Edge{Vector: q, ValidFrom: 100}); err != nil {
			t.Fatal(err)
		}
		ex, err := h.cli.ExportSnapshot(ctx, &chronodbv1.ExportSnapshotRequest{DestinationPath: "own.snap"})
		if err != nil {
			t.Fatal(err)
		}
		drain(t, ex.Recv)
		h.stop()
	}
	for i, dir := range dirs {
		snap, err := os.ReadFile(filepath.Join(dirs[1-i], "snapshots", "own.snap"))
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "snapshots", "other.snap"), snap, 0o600); err != nil {
			t.Fatal(err)
		}
		h := startHarness(t, dir)
		re, err := h.cli.RestoreSnapshot(ctx, &chronodbv1.RestoreSnapshotRequest{SourcePath: "other.snap"})
		if err != nil {
			t.Fatal(err)
		}
		for err == nil {
			_, err = re.Recv()
		}
		if err == io.EOF || status.Code(err) != codes.InvalidArgument {
			t.Errorf("restore: err = %v, want InvalidArgument", err)
		}
		res, err := h.cli.Search(ctx, &chronodbv1.SearchRequest{QueryVector: q, K: 1})
		if err != nil || len(res.Results) != 1 {
			t.Errorf("search after refused restore: %v, %v", res, err)
		}
		h.stop()
	}
}

func TestUnusableVectorsAreRefused(t *testing.T) {
	ctx := context.Background()
	good := []float32{1, 0}
	for name, dir := range map[string]string{"sq8": t.TempDir(), "float32": newFloatDir(t)} {
		t.Run(name, func(t *testing.T) {
			h := startHarness(t, dir)
			defer h.stop()
			ids, err := h.ingest(ctx, &chronodbv1.Edge{Vector: good, ValidFrom: 100})
			if err != nil {
				t.Fatal(err)
			}
			for _, x := range []float64{math.NaN(), math.Inf(1), math.Inf(-1), 1e30} {
				bad := []float32{0, float32(x)}
				_, err := h.ingest(ctx, &chronodbv1.Edge{Vector: bad, ValidFrom: 100})
				if status.Code(err) != codes.InvalidArgument {
					t.Errorf("ingest %v: %v", x, err)
				}
				_, err = h.cli.SupersedeEdge(ctx, &chronodbv1.SupersedeEdgeRequest{
					Id: ids[0], At: 200, Successor: &chronodbv1.Edge{Vector: bad},
				})
				if status.Code(err) != codes.InvalidArgument {
					t.Errorf("supersede %v: %v", x, err)
				}
				_, err = h.cli.Search(ctx, &chronodbv1.SearchRequest{QueryVector: bad, K: 1})
				if status.Code(err) != codes.InvalidArgument {
					t.Errorf("search %v: %v", x, err)
				}
			}
		})
	}
}
