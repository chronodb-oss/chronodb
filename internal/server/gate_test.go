package server_test

import (
	"context"
	"math"
	"math/rand"
	"os"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	chronodbv1 "github.com/chronodb-oss/chronodb/gen/go/chronodb/v1"
	"github.com/chronodb-oss/chronodb/internal/core"
	"github.com/chronodb-oss/chronodb/internal/engine"
	"github.com/chronodb-oss/chronodb/internal/index/graph"
	"github.com/chronodb-oss/chronodb/internal/storage/badger"
	bg "github.com/dgraph-io/badger/v4"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

func requireGates(t *testing.T) {
	t.Helper()
	if os.Getenv("CHRONODB_GATES") == "" {
		t.Skip("set CHRONODB_GATES=1 to run production gates")
	}
}

func envFloat(key string, def float64) float64 {
	v := strings.TrimSpace(os.Getenv(key))
	if v == "" {
		return def
	}
	f, err := strconv.ParseFloat(v, 64)
	if err != nil {
		return def
	}
	return f
}

func envInt(key string, def int) int {
	v := strings.TrimSpace(os.Getenv(key))
	if v == "" {
		return def
	}
	n, err := strconv.Atoi(v)
	if err != nil {
		return def
	}
	return n
}

func writeLegacyEdge(t *testing.T, store *badger.Store, e *core.Edge) {
	t.Helper()
	data, err := core.Marshal(e)
	if err != nil {
		t.Fatal(err)
	}
	graphVal := badger.EncodeGraphValue(e.ID, e.ValidFrom, e.ValidTo)
	err = store.DB().Update(func(txn *bg.Txn) error {
		if err := txn.Set(badger.EncodeEdgeKey(e.ID), data); err != nil {
			return err
		}
		if err := txn.Set(badger.EncodeGraphKeyLegacy(e.Source, e.Relation, e.Target), graphVal); err != nil {
			return err
		}
		if err := txn.Set(badger.EncodeReverseGraphKeyLegacy(e.Target, e.Relation, e.Source), graphVal); err != nil {
			return err
		}
		if err := txn.Set(badger.EncodeTemporalKey(e.ValidFrom, e.ID), nil); err != nil {
			return err
		}
		return txn.Set(badger.EncodeCommitKey(e.CommitT, e.ID), nil)
	})
	if err != nil {
		t.Fatal(err)
	}
}

func bfsIDs(db *engine.DB, node uint64, at int64) []uint64 {
	edges, err := graph.NewEngine(db.Store()).BFS(node, 1, at)
	if err != nil {
		return nil
	}
	out := make([]uint64, 0, len(edges))
	for _, e := range edges {
		out = append(out, e.ID)
	}
	return out
}

// Gate: ingesting a new version of a legacy (source,relation,target) must keep the old version
// visible at its valid time. Fails until Phase 1 migration lands.
func TestGate_LegacyKeyHistory(t *testing.T) {
	requireGates(t)
	dir := t.TempDir()
	store, err := badger.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	writeLegacyEdge(t, store, &core.Edge{
		ID: 1, Source: 10, Target: 20, Relation: 3,
		ValidFrom: 10, ValidTo: 20, CommitT: 1000,
		Vector: []int8{1, 2, 3, 4}, Payload: []byte("old"),
	})
	_ = store.Close()

	h := startHarness(t, dir)
	defer h.stop()
	ids, err := h.ingest(context.Background(), &chronodbv1.Edge{
		FromNode: 10, ToNode: 20, Relation: "3", ValidFrom: 20,
		Vector: []float32{0.1, 0.2, 0.3, 0.4}, Payload: []byte("new"),
	})
	if err != nil {
		t.Fatalf("ingest new version: %v", err)
	}
	got := bfsIDs(h.db, 10, 15)
	if len(got) != 1 || got[0] != 1 {
		t.Fatalf("legacy history at t=15: got %v want [1] (new ids=%v)", got, ids)
	}
	got = bfsIDs(h.db, 10, 25)
	if len(got) != 1 || got[0] != ids[0] {
		t.Fatalf("new version at t=25: got %v want %v", got, ids)
	}
}

// Gate: concurrent Delete RPCs on distinct IDs must all succeed (no Transaction Conflict).
func TestGate_ConcurrentDelete(t *testing.T) {
	requireGates(t)
	h := startHarness(t, t.TempDir())
	defer h.stop()
	r := rand.New(rand.NewSource(7))
	const n, dim, clients, each = 2000, 16, 4, 100
	batch := make([]*chronodbv1.Edge, 0, n)
	for i := 0; i < n; i++ {
		batch = append(batch, &chronodbv1.Edge{Vector: randF32(r, dim), ValidFrom: 10})
	}
	ids, err := h.ingest(context.Background(), batch...)
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	var wg sync.WaitGroup
	var ok, fail atomic.Int64
	for c := 0; c < clients; c++ {
		wg.Add(1)
		start := c * each
		go func(slice []uint64) {
			defer wg.Done()
			for _, id := range slice {
				_, err := h.cli.Delete(ctx, &chronodbv1.DeleteRequest{Ids: []uint64{id}})
				if err != nil {
					fail.Add(1)
					continue
				}
				ok.Add(1)
			}
		}(ids[start : start+each])
	}
	wg.Wait()
	if fail.Load() != 0 || ok.Load() != int64(clients*each) {
		t.Fatalf("concurrent delete: ok=%d fail=%d want ok=%d", ok.Load(), fail.Load(), clients*each)
	}
}

// Gate: ingesting id=MaxUint32 must not permanently exhaust auto-ID allocation.
func TestGate_IDSpaceJam(t *testing.T) {
	requireGates(t)
	h := startHarness(t, t.TempDir())
	defer h.stop()
	r := rand.New(rand.NewSource(3))
	ctx := context.Background()
	if _, err := h.ingest(ctx, &chronodbv1.Edge{Id: math.MaxUint32, Vector: randF32(r, 4), ValidFrom: 10}); err != nil {
		t.Fatalf("ingest max id: %v", err)
	}
	ids, err := h.ingest(ctx, &chronodbv1.Edge{Vector: randF32(r, 4), ValidFrom: 10})
	if err != nil {
		t.Fatalf("auto-id after MaxUint32: %v", err)
	}
	if len(ids) != 1 || ids[0] == 0 || ids[0] == math.MaxUint32 {
		t.Fatalf("auto ids=%v", ids)
	}
}

// Gate: unclean stop after deletes must not leave ghost vectors after reopen.
func TestGate_DeleteCrashSnapshot(t *testing.T) {
	requireGates(t)
	dir := t.TempDir()
	h := startHarness(t, dir)
	r := rand.New(rand.NewSource(11))
	const n, dim = 1000, 16
	batch := make([]*chronodbv1.Edge, 0, n)
	for i := 0; i < n; i++ {
		batch = append(batch, &chronodbv1.Edge{Vector: randF32(r, dim), ValidFrom: 10})
	}
	ids, err := h.ingest(context.Background(), batch...)
	if err != nil {
		t.Fatal(err)
	}
	// Force a clean snapshot so unclean stop leaves a stale snap behind.
	h.stop()

	h2 := startHarness(t, dir)
	if _, err := h2.cli.Delete(context.Background(), &chronodbv1.DeleteRequest{Ids: ids[:500]}); err != nil {
		t.Fatal(err)
	}
	// Unclean: stop gRPC and close Badger without writing hnsw.snap.
	_ = h2.cc.Close()
	h2.gs.Stop()
	if err := h2.db.Store().Close(); err != nil {
		t.Fatal(err)
	}

	db, err := engine.Open(dir)
	if err != nil {
		t.Fatalf("reopen: %v", err)
	}
	defer func() {
		if err := db.Close(); err != nil {
			t.Errorf("close: %v", err)
		}
	}()
	var storeN int
	_ = db.Store().StreamKeys(badger.PrefixEdge, func(k, _ []byte) error {
		if len(k) == 10 {
			storeN++
		}
		return nil
	})
	vecN := db.Indexer().Vectors().VectorNodeCount()
	if storeN != 500 {
		t.Fatalf("store edges=%d want 500", storeN)
	}
	if int(vecN) != 500 {
		t.Fatalf("vector nodes=%d want 500 (ghosts after crash)", vecN)
	}
}

// Gate: CloseEdge on a stored-but-unindexed edge must succeed and leave indexes consistent.
func TestGate_CloseUnindexed(t *testing.T) {
	requireGates(t)
	dir := t.TempDir()
	h := startHarness(t, dir)
	r := rand.New(rand.NewSource(5))
	ids, err := h.ingest(context.Background(),
		&chronodbv1.Edge{Vector: randF32(r, 4), ValidFrom: 10},
		&chronodbv1.Edge{Vector: randF32(r, 4), ValidFrom: 10},
		&chronodbv1.Edge{Vector: randF32(r, 4), ValidFrom: 10},
	)
	if err != nil {
		t.Fatal(err)
	}
	h.stop()

	// Remove one vector, then Close so hnsw.snap omits it while Badger still has the edge.
	db, err := engine.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	db.Indexer().Vectors().Remove(ids[2])
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}

	h2 := startHarness(t, dir)
	defer h2.stop()
	_, err = h2.cli.CloseEdge(context.Background(), &chronodbv1.CloseEdgeRequest{Id: ids[2], ValidTo: 500})
	if err != nil {
		t.Fatalf("CloseEdge on unindexed stored edge: %v", err)
	}
	e, err := h2.db.Store().GetEdge(ids[2])
	if err != nil {
		t.Fatal(err)
	}
	if e.ValidTo != 500 {
		t.Fatalf("valid_to=%d want 500", e.ValidTo)
	}
}

// Gate: Ingest must reject streams that would buffer beyond the configured memory ceiling.
func TestGate_IngestBuffer(t *testing.T) {
	requireGates(t)
	h := startHarness(t, t.TempDir())
	defer h.stop()
	st, err := h.cli.Ingest(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	// 40 messages × ~4 MiB vectors ≈ 160 MiB buffered under the 8 MiB per-message limit.
	dim := (4 << 20) / 4 // float32 count ≈ 4 MiB
	msg := &chronodbv1.Edge{Vector: make([]float32, dim), ValidFrom: 10}
	var sendErr error
	for i := 0; i < 40; i++ {
		if err := st.Send(&chronodbv1.IngestRequest{Edges: []*chronodbv1.Edge{msg}}); err != nil {
			sendErr = err
			break
		}
	}
	_, err = st.CloseAndRecv()
	if err == nil && sendErr == nil {
		t.Fatal("expected oversized ingest stream to be rejected")
	}
	// gRPC may surface the ResourceExhausted on Send (as EOF) or on CloseAndRecv.
	c := status.Code(err)
	if c != codes.ResourceExhausted && c != codes.InvalidArgument {
		if sendErr != nil {
			// Mid-stream abort without a status on CloseAndRecv still counts as rejection.
			return
		}
		t.Fatalf("want ResourceExhausted/InvalidArgument, got %v (%v)", c, err)
	}
}

// Gate: with most edges closed, Search must still return min(k, live) results.
func TestGate_ClosedFractionRecall(t *testing.T) {
	requireGates(t)
	h := startHarness(t, t.TempDir())
	defer h.stop()
	r := rand.New(rand.NewSource(13))
	const n, dim = 2000, 32
	batch := make([]*chronodbv1.Edge, 0, n)
	for i := 0; i < n; i++ {
		batch = append(batch, &chronodbv1.Edge{Vector: randF32(r, dim), ValidFrom: 10})
	}
	ids, err := h.ingest(context.Background(), batch...)
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	// Close 90%.
	for _, id := range ids[:1800] {
		if _, err := h.cli.CloseEdge(ctx, &chronodbv1.CloseEdgeRequest{Id: id, ValidTo: 11}); err != nil {
			t.Fatal(err)
		}
	}
	shortMax := envInt("CLOSED_90_SHORT_MAX", 0)
	short := 0
	for i := 0; i < 100; i++ {
		resp, err := h.cli.Search(ctx, &chronodbv1.SearchRequest{
			QueryVector: randF32(r, dim), K: 10, ValidAt: time.Now().Unix() + 3600,
		})
		if err != nil {
			t.Fatal(err)
		}
		if len(resp.GetResults()) < 10 {
			short++
		}
	}
	if short > shortMax {
		t.Fatalf("with 200 live edges, %d/100 searches returned fewer than 10 results (max %d)", short, shortMax)
	}
}

// Gate: delete latency must stay under DELETE_MS_PER_EDGE_MAX and not explode with N.
func TestGate_DeleteCost(t *testing.T) {
	requireGates(t)
	measure := func(n int) float64 {
		h := startHarness(t, t.TempDir())
		defer h.stop()
		r := rand.New(rand.NewSource(int64(n)))
		batch := make([]*chronodbv1.Edge, 0, n)
		for i := 0; i < n; i++ {
			batch = append(batch, &chronodbv1.Edge{Vector: randF32(r, 32), ValidFrom: 10})
		}
		ids, err := h.ingest(context.Background(), batch...)
		if err != nil {
			t.Fatal(err)
		}
		del := ids[:200]
		t0 := time.Now()
		if _, err := h.cli.Delete(context.Background(), &chronodbv1.DeleteRequest{Ids: del}); err != nil {
			t.Fatal(err)
		}
		return float64(time.Since(t0).Milliseconds()) / float64(len(del))
	}
	msPerEdgeMax := envFloat("DELETE_MS_PER_EDGE_MAX", 2)
	scaleMax := envFloat("DELETE_COST_SCALE_FACTOR_MAX", 3)
	ms5k := measure(5000)
	ms20k := measure(20000)
	t.Logf("delete ms/edge 5k=%.3f 20k=%.3f (max=%.2f scale_max=%.2f)", ms5k, ms20k, msPerEdgeMax, scaleMax)
	if ms5k > msPerEdgeMax || ms20k > msPerEdgeMax {
		t.Fatalf("delete ms/edge 5k=%.2f 20k=%.2f (want <= %.2f)", ms5k, ms20k, msPerEdgeMax)
	}
	if ms5k > 0 && ms20k > ms5k*scaleMax && ms20k > 1 {
		t.Fatalf("delete cost scaled too fast: 5k=%.2f 20k=%.2f (factor max %.2f)", ms5k, ms20k, scaleMax)
	}
}

// Gate: 8 search clients should get >=4x the single-client QPS on a host with 6 or more cores.
// Smaller hosts cannot reach that, so they need 1 + cores/2: 3x on 4 cores and 2x on 2. Searches
// that run one at a time measured 1.6x to 2.2x on 2 to 8 cores. A single round is too noisy to
// tell the two apart, so the gate uses the median of three.
func TestGate_SearchParallelSpeedup(t *testing.T) {
	requireGates(t)
	cores := runtime.GOMAXPROCS(0)
	if cores < 2 {
		t.Skip("needs at least 2 cores")
	}
	h := startHarness(t, t.TempDir())
	defer h.stop()
	r := rand.New(rand.NewSource(17))
	const n, dim = 5000, 32
	batch := make([]*chronodbv1.Edge, 0, n)
	for i := 0; i < n; i++ {
		batch = append(batch, &chronodbv1.Edge{Vector: randF32(r, dim), ValidFrom: 10})
	}
	if _, err := h.ingest(context.Background(), batch...); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	bench := func(clients int) float64 {
		var wg sync.WaitGroup
		var ops atomic.Int64
		t0 := time.Now()
		deadline := t0.Add(2 * time.Second)
		for c := 0; c < clients; c++ {
			wg.Add(1)
			go func(seed int64) {
				defer wg.Done()
				rr := rand.New(rand.NewSource(seed))
				for time.Now().Before(deadline) {
					if _, err := h.cli.Search(ctx, &chronodbv1.SearchRequest{QueryVector: randF32(rr, dim), K: 10}); err != nil {
						return
					}
					ops.Add(1)
				}
			}(int64(c + 1))
		}
		wg.Wait()
		return float64(ops.Load()) / time.Since(t0).Seconds()
	}
	speedupMin := min(envFloat("SEARCH_PARALLEL_SPEEDUP_MIN", 4), 1+float64(cores)/2)
	speedups := make([]float64, 3)
	for i := range speedups {
		q1, q8 := bench(1), bench(8)
		speedups[i] = q8 / q1
		t.Logf("search qps 1=%.0f 8=%.0f speedup=%.2f", q1, q8, speedups[i])
	}
	slices.Sort(speedups)
	if speedups[1] < speedupMin {
		t.Fatalf("median search speedup 8/1 = %.2f on %d cores; want >= %.2f", speedups[1], cores, speedupMin)
	}
}

// Gate: close DB under concurrent search must finish within shutdownTimeout budget.
func TestGate_ShutdownUnderLoad(t *testing.T) {
	requireGates(t)
	h := startHarness(t, t.TempDir())
	r := rand.New(rand.NewSource(19))
	const n, dim = 2000, 32
	batch := make([]*chronodbv1.Edge, 0, n)
	for i := 0; i < n; i++ {
		batch = append(batch, &chronodbv1.Edge{Vector: randF32(r, dim), ValidFrom: 10})
	}
	if _, err := h.ingest(context.Background(), batch...); err != nil {
		h.stop()
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	var wg sync.WaitGroup
	for c := 0; c < 8; c++ {
		wg.Add(1)
		go func(seed int64) {
			defer wg.Done()
			rr := rand.New(rand.NewSource(seed))
			for {
				select {
				case <-ctx.Done():
					return
				default:
				}
				_, _ = h.cli.Search(ctx, &chronodbv1.SearchRequest{QueryVector: randF32(rr, dim), K: 10})
			}
		}(int64(c + 1))
	}
	time.Sleep(500 * time.Millisecond)
	t0 := time.Now()
	cancel()
	h.stop()
	wg.Wait()
	elapsed := time.Since(t0)
	if elapsed > 30*time.Second {
		t.Fatalf("shutdown under load took %s; want <= 30s", elapsed)
	}
	t.Logf("shutdown under load: %s", elapsed)
}

// Gate: reopen after close must restore vector/index counts (upgrade / restart drill).
func TestGate_UpgradeReopen(t *testing.T) {
	requireGates(t)
	dir := t.TempDir()
	h := startHarness(t, dir)
	r := rand.New(rand.NewSource(23))
	const n, dim = 500, 16
	batch := make([]*chronodbv1.Edge, 0, n)
	for i := 0; i < n; i++ {
		batch = append(batch, &chronodbv1.Edge{Vector: randF32(r, dim), ValidFrom: 10})
	}
	ids, err := h.ingest(context.Background(), batch...)
	if err != nil {
		h.stop()
		t.Fatal(err)
	}
	if len(ids) != n {
		h.stop()
		t.Fatalf("ingested %d want %d", len(ids), n)
	}
	h.stop()

	db, err := engine.Open(dir)
	if err != nil {
		t.Fatalf("reopen: %v", err)
	}
	defer func() {
		if err := db.Close(); err != nil {
			t.Errorf("close: %v", err)
		}
	}()
	got := int(db.Indexer().Vectors().VectorNodeCount())
	if got != n {
		t.Fatalf("vector nodes after reopen=%d want %d", got, n)
	}
}
