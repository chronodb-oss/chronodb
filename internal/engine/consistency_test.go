package engine

import (
	"runtime"
	"strconv"
	"testing"

	"github.com/chronodb-oss/chronodb/internal/core"
	"github.com/chronodb-oss/chronodb/internal/index/vector"
)

func openTestDB(t *testing.T, dir string) *DB {
	t.Helper()
	db, err := Open(dir)
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	return db
}

func closeTestDB(t *testing.T, db *DB) {
	t.Helper()
	if err := db.Close(); err != nil {
		t.Fatalf("close: %v", err)
	}
}

func testEdge(id uint64, vec []float32, from, to int64, tags ...uint32) *core.Edge {
	return &core.Edge{
		ID: id, Source: 1, Target: 2, Relation: 1,
		Vector:    vector.QuantizeSQ8(vec),
		ValidFrom: from, ValidTo: to,
		AttrIDs: tags,
		Payload: []byte("edge-" + strconv.FormatUint(id, 10)),
	}
}

func searchIDs(t *testing.T, db *DB, q []float32, opts QueryOptions) []uint64 {
	t.Helper()
	if opts.K == 0 {
		opts.K = 10
	}
	res, err := db.Executor().ExecuteSearch(q, opts)
	if err != nil {
		t.Fatalf("search: %v", err)
	}
	ids := make([]uint64, 0, len(res.Hits))
	for _, h := range res.Hits {
		ids = append(ids, h.Edge.ID)
	}
	return ids
}

// tenantTags interns tenant=<v> for each value and returns the key ID plus the tag IDs.
func tenantTags(t *testing.T, db *DB, vals ...string) (uint32, []uint32) {
	t.Helper()
	kid, err := db.Registry().InternKey("tenant")
	if err != nil {
		t.Fatal(err)
	}
	tags := make([]uint32, len(vals))
	for i, v := range vals {
		if tags[i], err = db.Registry().InternTag("tenant", v); err != nil {
			t.Fatal(err)
		}
	}
	return kid, tags
}

var unitX = []float32{1, 0, 0, 0}

// Re-ingesting an edge under a new tag must drop it from the old tag's filter.
func TestUpsertDropsStaleTags(t *testing.T) {
	for _, mode := range []string{"AddEdge", "IngestBatch"} {
		t.Run(mode, func(t *testing.T) {
			db := openTestDB(t, t.TempDir())
			defer closeTestDB(t, db)
			kid, tags := tenantTags(t, db, "A", "B")
			put := func(e *core.Edge) {
				t.Helper()
				var err error
				if mode == "AddEdge" {
					err = db.Executor().AddEdge(e)
				} else {
					err = db.Executor().IngestBatch([]*core.Edge{e})
				}
				if err != nil {
					t.Fatal(err)
				}
			}
			put(testEdge(1, unitX, 100, core.CurrentValidTo, tags[0]))
			put(testEdge(1, unitX, 100, core.CurrentValidTo, tags[1]))
			if got := searchIDs(t, db, unitX, QueryOptions{ValidAt: 150, Attributes: map[uint32]string{kid: "A"}}); len(got) != 0 {
				t.Errorf("tenant A sees an edge now owned by tenant B: %v", got)
			}
			if got := searchIDs(t, db, unitX, QueryOptions{ValidAt: 150, Attributes: map[uint32]string{kid: "B"}}); len(got) != 1 {
				t.Errorf("tenant B results = %v, want [1]", got)
			}
		})
	}
}

// A crash after the edge is durable, but before any index saw it, must not lose its tags.
func TestTagsSurviveCrashBeforeIndexing(t *testing.T) {
	dir := t.TempDir()
	db := openTestDB(t, dir)
	kid, tags := tenantTags(t, db, "A")
	e := testEdge(1, unitX, 100, core.CurrentValidTo, tags[0])
	e.CommitT = core.NowCommitTime()
	if _, err := db.Store().PutEdges([]*core.Edge{e}); err != nil {
		t.Fatal(err)
	}
	closeTestDB(t, db)

	db = openTestDB(t, dir)
	defer closeTestDB(t, db)
	if got := searchIDs(t, db, unitX, QueryOptions{ValidAt: 150, Attributes: map[uint32]string{kid: "A"}}); len(got) != 1 {
		t.Errorf("stored edge is invisible to its own tag after reopen: %v", got)
	}
}

// Search settings passed to Open must win over the ones frozen in a snapshot.
func TestReopenHonorsConfig(t *testing.T) {
	dir := t.TempDir()
	db := openTestDB(t, dir)
	if err := db.Executor().AddEdge(testEdge(1, unitX, 100, core.CurrentValidTo)); err != nil {
		t.Fatal(err)
	}
	closeTestDB(t, db)

	cfg := vector.DefaultConfig()
	cfg.EfSearch, cfg.EfConstruction = 256, 400
	db, err := OpenWithConfig(dir, cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer closeTestDB(t, db)
	g := db.Indexer().Vectors().Graph()
	if g.EfSearch != 256 || g.EfConstruction != 400 {
		t.Errorf("ef_search=%d ef_construction=%d, want 256 and 400", g.EfSearch, g.EfConstruction)
	}
}

// Tag cardinality must not translate into goroutines (one per user or tenant).
func TestTagIngestDoesNotLeakGoroutines(t *testing.T) {
	db := openTestDB(t, t.TempDir())
	defer closeTestDB(t, db)
	const n = 200
	edges := make([]*core.Edge, n)
	for i := range edges {
		tag, err := db.Registry().InternTag("user", strconv.Itoa(i))
		if err != nil {
			t.Fatal(err)
		}
		edges[i] = testEdge(uint64(i+1), []float32{1, float32(i) / n, 0, 0}, 100, core.CurrentValidTo, tag)
	}
	before := runtime.NumGoroutine()
	if err := db.Executor().IngestBatch(edges); err != nil {
		t.Fatal(err)
	}
	if grew := runtime.NumGoroutine() - before; grew > n/10 {
		t.Errorf("ingesting %d distinct tags started %d goroutines", n, grew)
	}
}
