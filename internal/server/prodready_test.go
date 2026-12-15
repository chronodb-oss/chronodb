package server_test

import (
	"context"
	"math"
	"math/rand"
	"net"
	"os"
	"sync"
	"sync/atomic"
	"testing"

	chronodbv1 "github.com/chronodb-oss/chronodb/gen/go/chronodb/v1"
	"github.com/chronodb-oss/chronodb/internal/core"
	"github.com/chronodb-oss/chronodb/internal/engine"
	"github.com/chronodb-oss/chronodb/internal/index/graph"
	"github.com/chronodb-oss/chronodb/internal/server"
	"github.com/chronodb-oss/chronodb/internal/storage/badger"
	bg "github.com/dgraph-io/badger/v4"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"
)

type harness struct {
	t   *testing.T
	db  *engine.DB
	gs  *grpc.Server
	cc  *grpc.ClientConn
	cli chronodbv1.ChronoDBServiceClient
}

func startHarness(t *testing.T, dir string) *harness {
	t.Helper()
	// Auth reads process env at request time. Clear any inherited password so
	// gates stay open by default. Tests that need auth must t.Setenv after this.
	t.Setenv("CHRONODB_PASSWORD", "")
	db, err := engine.Open(dir)
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	lis, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	svc := server.New(db)
	gs := grpc.NewServer(
		grpc.MaxRecvMsgSize(8<<20),
		grpc.MaxSendMsgSize(8<<20),
		grpc.UnaryInterceptor(svc.UnaryAuthInterceptor),
		grpc.StreamInterceptor(svc.StreamAuthInterceptor),
	)
	chronodbv1.RegisterChronoDBServiceServer(gs, svc)
	go func() { _ = gs.Serve(lis) }()
	cc, err := grpc.NewClient(lis.Addr().String(), grpc.WithTransportCredentials(insecure.NewCredentials()))
	if err != nil {
		t.Fatal(err)
	}
	return &harness{t: t, db: db, gs: gs, cc: cc, cli: chronodbv1.NewChronoDBServiceClient(cc)}
}

func (h *harness) stop() {
	_ = h.cc.Close()
	h.gs.GracefulStop()
	if err := h.db.Close(); err != nil {
		h.t.Fatalf("close: %v", err)
	}
}

func (h *harness) withToken(ctx context.Context, tok string) context.Context {
	if tok == "" {
		return ctx
	}
	return metadata.AppendToOutgoingContext(ctx, "session-token", tok)
}

func (h *harness) login(password string) string {
	h.t.Helper()
	resp, err := h.cli.Login(context.Background(), &chronodbv1.LoginRequest{Username: "admin", Password: password})
	if err != nil {
		h.t.Fatalf("login: %v", err)
	}
	return resp.GetSessionToken()
}

func (h *harness) ingest(ctx context.Context, edges ...*chronodbv1.Edge) ([]uint64, error) {
	st, err := h.cli.Ingest(ctx)
	if err != nil {
		return nil, err
	}
	if err := st.Send(&chronodbv1.IngestRequest{Edges: edges}); err != nil {
		return nil, err
	}
	resp, err := st.CloseAndRecv()
	if err != nil {
		return nil, err
	}
	return resp.GetIds(), nil
}

func randF32(r *rand.Rand, dim int) []float32 {
	v := make([]float32, dim)
	for i := range v {
		v[i] = r.Float32()*2 - 1
	}
	return v
}

// G1: delete a large fraction then search extensively without panic.
func TestProd_DeleteThenSearchAtScale(t *testing.T) {
	h := startHarness(t, t.TempDir())
	defer h.stop()
	r := rand.New(rand.NewSource(42))
	// Keep the default path light for CI's 300s budget; SCALE=1 exercises larger churn.
	n, searches := 2000, 2000
	if os.Getenv("SCALE") != "" {
		n, searches = 5000, 10_000
	}
	const dim = 32
	batch := make([]*chronodbv1.Edge, 0, n)
	for i := 0; i < n; i++ {
		batch = append(batch, &chronodbv1.Edge{Vector: randF32(r, dim), ValidFrom: 10})
	}
	ids, err := h.ingest(context.Background(), batch...)
	if err != nil {
		t.Fatal(err)
	}
	if len(ids) != n {
		t.Fatalf("ids=%d", len(ids))
	}
	del := make([]uint64, 0, n/2)
	for _, i := range r.Perm(n)[:n/2] {
		del = append(del, ids[i])
	}
	resp, err := h.cli.Delete(context.Background(), &chronodbv1.DeleteRequest{Ids: del})
	if err != nil {
		t.Fatal(err)
	}
	if resp.GetDeleted() != uint32(len(del)) {
		t.Fatalf("deleted=%d want %d", resp.GetDeleted(), len(del))
	}
	ctx := context.Background()
	for i := 0; i < searches; i++ {
		_, err := h.cli.Search(ctx, &chronodbv1.SearchRequest{QueryVector: randF32(r, dim), K: 10})
		if err != nil {
			t.Fatalf("search %d: %v", i, err)
		}
	}
}

// G2: many CloseEdge calls must not crash; closed edges remain searchable.
func TestProd_CloseEdgeLoop(t *testing.T) {
	h := startHarness(t, t.TempDir())
	defer h.stop()
	r := rand.New(rand.NewSource(9))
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
	for i := 0; i < 500; i++ {
		id := ids[i%len(ids)]
		_, err := h.cli.CloseEdge(ctx, &chronodbv1.CloseEdgeRequest{Id: id, ValidTo: math.MaxInt64 - 1})
		if err != nil {
			t.Fatalf("close %d id=%d: %v", i, id, err)
		}
	}
	for i := 0; i < 1000; i++ {
		if _, err := h.cli.Search(ctx, &chronodbv1.SearchRequest{QueryVector: randF32(r, dim), K: 10}); err != nil {
			t.Fatalf("search after close: %v", err)
		}
	}
}

// G3: rejected huge IDs must not poison the generator or overwrite edges.
func TestProd_IDPoisonRejected(t *testing.T) {
	h := startHarness(t, t.TempDir())
	defer h.stop()
	r := rand.New(rand.NewSource(1))
	ctx := context.Background()
	if _, err := h.ingest(ctx,
		&chronodbv1.Edge{Id: 1, Vector: randF32(r, 4), Payload: []byte("a"), ValidFrom: 10},
		&chronodbv1.Edge{Id: 2, Vector: randF32(r, 4), Payload: []byte("b"), ValidFrom: 10},
		&chronodbv1.Edge{Id: 3, Vector: randF32(r, 4), Payload: []byte("c"), ValidFrom: 10},
	); err != nil {
		t.Fatal(err)
	}
	_, err := h.ingest(ctx, &chronodbv1.Edge{Id: math.MaxUint64, Vector: randF32(r, 4), ValidFrom: 10})
	if status.Code(err) != codes.InvalidArgument {
		t.Fatalf("want InvalidArgument for MaxUint64, got %v", err)
	}
	_, err = h.ingest(ctx, &chronodbv1.Edge{Id: uint64(math.MaxUint32) + 5, Vector: randF32(r, 4), ValidFrom: 10})
	if status.Code(err) != codes.InvalidArgument {
		t.Fatalf("want InvalidArgument for >MaxUint32, got %v", err)
	}
	ids, err := h.ingest(ctx,
		&chronodbv1.Edge{Vector: randF32(r, 4), Payload: []byte("new-a"), ValidFrom: 10},
		&chronodbv1.Edge{Vector: randF32(r, 4), Payload: []byte("new-b"), ValidFrom: 10},
		&chronodbv1.Edge{Vector: randF32(r, 4), Payload: []byte("new-c"), ValidFrom: 10},
	)
	if err != nil {
		t.Fatalf("auto ingest after reject: %v", err)
	}
	for _, id := range ids {
		if id <= 3 {
			t.Fatalf("auto id %d reused existing ids", id)
		}
	}
	ge, err := h.cli.GetEdge(ctx, &chronodbv1.GetEdgeRequest{Id: 2})
	if err != nil {
		t.Fatal(err)
	}
	if string(ge.GetEdge().GetPayload()) != "b" {
		t.Fatalf("edge 2 overwritten: %q", ge.GetEdge().GetPayload())
	}
}

// G4: concurrent first-ingest with conflicting dims — DB must remain reopenable.
func TestProd_ConcurrentFirstIngestDims(t *testing.T) {
	dir := t.TempDir()
	h := startHarness(t, dir)
	ctx := context.Background()
	var wg sync.WaitGroup
	var okCount, failCount atomic.Int64
	for i := 0; i < 20; i++ {
		wg.Add(1)
		dim := 4 + (i % 2)
		go func(dim int, seed int64) {
			defer wg.Done()
			rr := rand.New(rand.NewSource(seed))
			_, err := h.ingest(ctx, &chronodbv1.Edge{Vector: randF32(rr, dim), ValidFrom: 10})
			if err != nil {
				failCount.Add(1)
				return
			}
			okCount.Add(1)
		}(dim, int64(100+i))
	}
	wg.Wait()
	h.stop()
	if okCount.Load() < 1 {
		t.Fatal("expected at least one successful ingest")
	}
	db, err := engine.Open(dir)
	if err != nil {
		t.Fatalf("reopen after mixed dims: %v (ok=%d fail=%d)", err, okCount.Load(), failCount.Load())
	}
	_ = db.Close()
}

// G5: oversized k rejected.
func TestProd_SearchKCap(t *testing.T) {
	h := startHarness(t, t.TempDir())
	defer h.stop()
	r := rand.New(rand.NewSource(5))
	if _, err := h.ingest(context.Background(), &chronodbv1.Edge{Vector: randF32(r, 8), ValidFrom: 10}); err != nil {
		t.Fatal(err)
	}
	_, err := h.cli.Search(context.Background(), &chronodbv1.SearchRequest{QueryVector: randF32(r, 8), K: 20_000_000})
	if status.Code(err) != codes.InvalidArgument {
		t.Fatalf("want InvalidArgument, got %v", err)
	}
}

// G6: password auth gates data RPCs.
func TestProd_AuthRequired(t *testing.T) {
	h := startHarness(t, t.TempDir())
	defer h.stop()
	t.Setenv("CHRONODB_PASSWORD", "s3cret")
	r := rand.New(rand.NewSource(6))
	ctx := context.Background()

	_, err := h.cli.Login(ctx, &chronodbv1.LoginRequest{Username: "u", Password: "wrong"})
	if status.Code(err) != codes.Unauthenticated {
		t.Fatalf("bad login: %v", err)
	}
	_, err = h.ingest(ctx, &chronodbv1.Edge{Vector: randF32(r, 4), ValidFrom: 10})
	// Stream auth rejection is Unauthenticated when the status is delivered; some
	// gRPC stacks surface it as EOF/Unknown on the client Send/CloseAndRecv path.
	if err == nil {
		t.Fatal("unauthenticated ingest: want error, got nil")
	}
	if c := status.Code(err); c != codes.Unauthenticated && c != codes.Unknown {
		t.Fatalf("unauthenticated ingest: want Unauthenticated/Unknown, got %v (%v)", c, err)
	}
	tok := h.login("s3cret")
	authed := h.withToken(ctx, tok)
	if _, err := h.ingest(authed, &chronodbv1.Edge{Vector: randF32(r, 4), ValidFrom: 10}); err != nil {
		t.Fatalf("authed ingest: %v", err)
	}
	if _, err := h.cli.Search(authed, &chronodbv1.SearchRequest{QueryVector: randF32(r, 4), K: 5}); err != nil {
		t.Fatalf("authed search: %v", err)
	}
	if _, err := h.cli.Delete(ctx, &chronodbv1.DeleteRequest{Ids: []uint64{1}}); status.Code(err) != codes.Unauthenticated {
		t.Fatalf("unauthenticated delete: %v", err)
	}
}

// G7: legacy 20-byte graph keys are removed on rewrite/delete (no duplicates / no stale keys).
func TestProd_LegacyGraphKeys(t *testing.T) {
	dir := t.TempDir()
	store, err := badger.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	e := &core.Edge{
		ID: 1, Source: 10, Target: 20, Relation: 3,
		ValidFrom: 10, ValidTo: core.CurrentValidTo, CommitT: core.NowCommitTime(),
		VectorFloat: []float32{0.1, 0.2, 0.3, 0.4}, Payload: []byte("legacy"),
	}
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

	// Rewrite via PutEdge should replace legacy keys with 28-byte keys.
	e.ValidTo = 99
	e.CommitT = core.NowCommitTime()
	if err := store.PutEdge(e); err != nil {
		t.Fatal(err)
	}

	var g20, g28 int
	err = store.DB().View(func(txn *bg.Txn) error {
		it := txn.NewIterator(bg.DefaultIteratorOptions)
		defer it.Close()
		for it.Seek(badger.PrefixGraph); it.ValidForPrefix(badger.PrefixGraph); it.Next() {
			switch len(it.Item().Key()) {
			case 20:
				g20++
			case 28:
				g28++
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if g20 != 0 || g28 != 1 {
		t.Fatalf("after rewrite: legacy=%d new=%d", g20, g28)
	}

	ge := graph.NewEngine(store)
	ids, err := ge.Neighbors(10, 3)
	if err != nil {
		t.Fatal(err)
	}
	if len(ids) != 1 || ids[0] != 20 {
		t.Fatalf("neighbors=%v", ids)
	}

	if _, ok, err := store.DeleteEdge(1); err != nil || !ok {
		t.Fatalf("delete: ok=%v err=%v", ok, err)
	}
	g20, g28 = 0, 0
	_ = store.DB().View(func(txn *bg.Txn) error {
		it := txn.NewIterator(bg.DefaultIteratorOptions)
		defer it.Close()
		for it.Seek(badger.PrefixGraph); it.ValidForPrefix(badger.PrefixGraph); it.Next() {
			switch len(it.Item().Key()) {
			case 20:
				g20++
			case 28:
				g28++
			}
		}
		return nil
	})
	if g20 != 0 || g28 != 0 {
		t.Fatalf("after delete: legacy=%d new=%d", g20, g28)
	}
	_ = store.Close()
}

// G10b: optional 50k ingest → 10k delete → search/close mixed (set SCALE=1).
func TestProd_Scale50k(t *testing.T) {
	if os.Getenv("SCALE") == "" {
		t.Skip("SCALE not set")
	}
	h := startHarness(t, t.TempDir())
	defer h.stop()
	r := rand.New(rand.NewSource(99))
	const n, dim = 50_000, 32
	const chunk = 2000
	ctx := context.Background()
	var allIDs []uint64
	for off := 0; off < n; off += chunk {
		batch := make([]*chronodbv1.Edge, 0, chunk)
		for i := 0; i < chunk; i++ {
			batch = append(batch, &chronodbv1.Edge{Vector: randF32(r, dim), ValidFrom: 10})
		}
		ids, err := h.ingest(ctx, batch...)
		if err != nil {
			t.Fatalf("ingest chunk %d: %v", off, err)
		}
		allIDs = append(allIDs, ids...)
	}
	if len(allIDs) != n {
		t.Fatalf("ids=%d", len(allIDs))
	}
	del := allIDs[:10_000]
	if _, err := h.cli.Delete(ctx, &chronodbv1.DeleteRequest{Ids: del}); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 5000; i++ {
		if _, err := h.cli.Search(ctx, &chronodbv1.SearchRequest{QueryVector: randF32(r, dim), K: 10}); err != nil {
			t.Fatalf("search: %v", err)
		}
	}
	for i := 0; i < 200; i++ {
		id := allIDs[10_000+i]
		if _, err := h.cli.CloseEdge(ctx, &chronodbv1.CloseEdgeRequest{Id: id, ValidTo: math.MaxInt64 - 1}); err != nil {
			t.Fatalf("close: %v", err)
		}
	}
}

// G10: mixed concurrent ingest+search under load (no CloseEdge/Delete needed — covered above).
func TestProd_ConcurrentIngestSearch(t *testing.T) {
	h := startHarness(t, t.TempDir())
	defer h.stop()
	r := rand.New(rand.NewSource(2))
	const n, dim = 3000, 32
	batch := make([]*chronodbv1.Edge, 0, n)
	for i := 0; i < n; i++ {
		batch = append(batch, &chronodbv1.Edge{Vector: randF32(r, dim), ValidFrom: 10})
	}
	if _, err := h.ingest(context.Background(), batch...); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	var wg sync.WaitGroup
	var errs atomic.Int64
	for w := 0; w < 8; w++ {
		wg.Add(1)
		go func(seed int64) {
			defer wg.Done()
			rr := rand.New(rand.NewSource(seed))
			for i := 0; i < 200; i++ {
				if _, err := h.cli.Search(ctx, &chronodbv1.SearchRequest{QueryVector: randF32(rr, dim), K: 10}); err != nil {
					errs.Add(1)
				}
			}
		}(int64(w + 1))
	}
	for w := 0; w < 2; w++ {
		wg.Add(1)
		go func(seed int64) {
			defer wg.Done()
			rr := rand.New(rand.NewSource(seed))
			for i := 0; i < 50; i++ {
				if _, err := h.ingest(ctx, &chronodbv1.Edge{Vector: randF32(rr, dim), ValidFrom: 10}); err != nil {
					errs.Add(1)
				}
			}
		}(int64(100 + w))
	}
	wg.Wait()
	if errs.Load() != 0 {
		t.Fatalf("unexpected errors=%d", errs.Load())
	}
}
