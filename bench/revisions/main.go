// Command revisions measures search on a database whose facts keep changing.
//
// The row count stays fixed while the number of revisions per fact grows, so an index that only
// cares about its size would score the same in every run. Every answer is checked against an
// exact scan of the facts that were valid at the time asked about.
package main

import (
	"encoding/binary"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"log"
	"math"
	"math/rand"
	"os"
	"path/filepath"
	"runtime"
	"runtime/debug"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/chronodb-oss/chronodb/internal/core"
	"github.com/chronodb-oss/chronodb/internal/engine"
	"github.com/chronodb-oss/chronodb/internal/index/vector"
	"github.com/chronodb-oss/chronodb/internal/storage/badger"
)

const (
	topK       = 10
	roundLen   = 100 // seconds of valid time between revisions
	oversample = 10  // how many times topK the post-filter baseline fetches

	timedPasses = 3 // over all queries, after one to warm up
)

type report struct {
	StartedAt string  `json:"started_at"`
	Machine   machine `json:"machine"`
	Settings  struct {
		Vectors  string  `json:"vectors"`
		Dims     int     `json:"dims"`
		Rows     int     `json:"rows"`
		Queries  int     `json:"queries"`
		Tenants  int     `json:"tenants"`
		Drift    float64 `json:"drift"`
		Index    string  `json:"index"`
		EfSearch []int   `json:"ef_search"`
		EfBuild  int     `json:"ef_construction"`
		Sync     bool    `json:"sync_writes"`
		Clients  int     `json:"clients"`
		Groups   bool    `json:"revision_groups"`
	} `json:"settings"`
	Runs []run `json:"runs"`
}

type machine struct {
	CPU    string `json:"cpu"`
	Cores  int    `json:"logical_cpus"`
	OS     string `json:"os"`
	Arch   string `json:"arch"`
	Go     string `json:"go"`
	Commit string `json:"commit"`
}

type run struct {
	Revisions       int      `json:"revisions_per_fact"`
	Facts           int      `json:"facts"`
	Rows            int      `json:"rows"`
	GraphNodes      int      `json:"graph_nodes"` // below rows when revisions share a node
	InsertPerSec    float64  `json:"inserts_per_sec"`
	SupersedePerSec float64  `json:"supersedes_per_sec,omitempty"`
	DiskBytes       int64    `json:"disk_bytes"`
	Queries         []result `json:"queries"`
}

type result struct {
	Name   string  `json:"name"`
	Ef     int     `json:"ef_search"`
	Live   int     `json:"live_facts"`
	Recall float64 `json:"recall_at_10"`
	// Wrong counts results that were not valid at the time asked about, or lacked the tag.
	Wrong int     `json:"wrong_results"`
	Short int     `json:"short_answers"` // queries that returned too few results
	P50Ms float64 `json:"p50_ms"`
	P99Ms float64 `json:"p99_ms"`
	QPS   float64 `json:"qps"` // with all clients
}

func main() {
	log.SetFlags(0)
	if err := mainErr(); err != nil {
		log.Fatalf("revisions: %v", err)
	}
}

func mainErr() error {
	data := flag.String("vectors", "", "fvecs file with base vectors (empty: generate clustered vectors)")
	queryFile := flag.String("queries", "", "fvecs file with query vectors (required with -vectors)")
	rows := flag.Int("rows", 100_000, "rows per run, revisions included")
	revs := flag.String("revisions", "1,5,20,50", "revisions per fact, one run each")
	nq := flag.Int("n", 500, "queries per measurement")
	tenants := flag.Int("tenants", 100, "facts are spread over this many tenant tags")
	dims := flag.Int("dims", 128, "dimensions of generated vectors")
	drift := flag.Float64("drift", 0.05, "distance between consecutive revisions of a fact (vectors have length 1)")
	useFloat := flag.Bool("float", false, "index float32 vectors instead of the default SQ8")
	noGroups := flag.Bool("no-groups", false, "give every revision its own graph node, to measure what grouping them gains")
	efs := flag.String("ef", "", "ef_search values to measure, such as 32,64,128 (empty: the engine default)")
	sync := flag.Bool("sync", false, "fsync every write, as chronod does")
	clients := flag.Int("clients", runtime.NumCPU(), "concurrent clients for the throughput numbers")
	dir := flag.String("workdir", "", "where to create the temporary databases (empty: the system temp directory)")
	out := flag.String("out", "", "also write the results as JSON to this file")
	export := flag.String("export", "", "also write each run's vectors and right answers below this directory, for compare.py")
	flag.Parse()
	if flag.NArg() > 0 {
		return fmt.Errorf("unexpected argument %q", flag.Arg(0))
	}

	counts, err := parseInts(*revs)
	if err != nil {
		return fmt.Errorf("-revisions: %w", err)
	}
	for _, v := range counts {
		if *rows/v < max(topK, *tenants) {
			return fmt.Errorf("-revisions: %d is too many for %d rows", v, *rows)
		}
	}
	facts := *rows / slices.Min(counts)

	rng := rand.New(rand.NewSource(1))
	rep := report{StartedAt: time.Now().UTC().Format(time.RFC3339), Machine: describeMachine()}
	var base, queries [][]float32
	if *data == "" {
		rep.Settings.Vectors = "generated"
		all := clustered(rng, facts+*nq, *dims)
		base, queries = all[:facts], all[facts:]
	} else {
		rep.Settings.Vectors = filepath.Base(*data)
		if base, err = readFvecs(*data, facts); err != nil {
			return err
		}
		if queries, err = readFvecs(*queryFile, *nq); err != nil {
			return err
		}
		if len(base) < facts || len(queries) == 0 {
			return fmt.Errorf("%s has %d vectors, need %d, and %d queries", *data, len(base), facts, len(queries))
		}
	}

	cfg := vector.DefaultConfig()
	rep.Settings.Index = "sq8 cosine"
	if *useFloat {
		cfg.Type = vector.HNSW_FLAT
		rep.Settings.Index = "float32 cosine"
	}
	cfg.NoGroups = *noGroups
	beams := []int{cfg.EfSearch}
	if *efs != "" {
		if beams, err = parseInts(*efs); err != nil {
			return fmt.Errorf("-ef: %w", err)
		}
	}
	s := &rep.Settings
	s.Dims, s.Rows, s.Queries, s.Tenants, s.Drift = len(base[0]), *rows, len(queries), *tenants, *drift
	s.EfSearch, s.EfBuild, s.Sync, s.Clients = beams, cfg.EfConstruction, *sync, *clients
	s.Groups = !*noGroups

	m := rep.Machine
	fmt.Printf("%s, %d logical CPUs, %s/%s, %s, commit %s\n", m.CPU, m.Cores, m.OS, m.Arch, m.Go, m.Commit)
	fmt.Printf("%s vectors, %d dims, %s, ef_search %v, %d clients, revision groups %t\n\n", s.Vectors, s.Dims, s.Index, s.EfSearch, s.Clients, s.Groups)
	for _, v := range counts {
		b := &bench{rng: rng, queries: queries, base: base[:*rows/v], revisions: v, tenants: *tenants,
			drift: *drift, clients: *clients, float: *useFloat, efs: beams}
		if *export != "" {
			b.export = filepath.Join(*export, fmt.Sprintf("r%d", v))
		}
		r, err := b.run(*dir, cfg, *sync)
		if err != nil {
			return fmt.Errorf("%d revisions: %w", v, err)
		}
		rep.Runs = append(rep.Runs, *r)
		r.print()
	}
	if *out == "" {
		return nil
	}
	j, err := json.MarshalIndent(rep, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(*out, append(j, '\n'), 0o644)
}

type bench struct {
	rng       *rand.Rand
	queries   [][]float32
	base      [][]float32
	revisions int
	tenants   int
	drift     float64
	clients   int
	float     bool
	efs       []int
	export    string

	db   *engine.DB
	ids  [][]uint64    // by round, then fact
	vecs [][][]float32 // likewise
	tags []uint32      // by tenant

	truths map[truthKey][][]uint64 // by query
}

type truthKey struct {
	round  int
	tagged bool
}

// truth returns the right answers to every query, computing them once.
func (b *bench) truth(round int, tagged bool) [][]uint64 {
	key := truthKey{round, tagged}
	if t, ok := b.truths[key]; ok {
		return t
	}
	t := make([][]uint64, len(b.queries))
	var next atomic.Int64
	var wg sync.WaitGroup
	for range runtime.NumCPU() {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for q := int(next.Add(1)) - 1; q < len(t); q = int(next.Add(1)) - 1 {
				t[q] = b.exact(q, round, tagged)
			}
		}()
	}
	wg.Wait()
	if b.truths == nil {
		b.truths = map[truthKey][][]uint64{}
	}
	b.truths[key] = t
	return t
}

func (b *bench) edge(id uint64, fact int, vec []float32) *core.Edge {
	e := &core.Edge{ID: id, Source: uint64(1_000_000_000 + fact), Target: uint64(2_000_000_000 + fact), Relation: 1,
		AttrIDs: []uint32{b.tags[fact%b.tenants]}, Payload: []byte("fact " + strconv.Itoa(fact))}
	if b.float {
		e.VectorFloat = vec
	} else {
		e.Vector = vector.QuantizeSQ8(vec)
	}
	return e
}

func (b *bench) run(parent string, cfg vector.IndexConfig, sync bool) (r *run, err error) {
	dir, err := os.MkdirTemp(parent, "chronodb-revisions-*")
	if err != nil {
		return nil, err
	}
	defer func() { err = errors.Join(err, os.RemoveAll(dir)) }()
	b.db, err = engine.OpenWithConfigAndStore(dir, cfg, badger.OpenOptions{SyncWrites: sync})
	if err != nil {
		return nil, err
	}
	closed := false
	defer func() {
		if !closed {
			err = errors.Join(err, b.db.Close())
		}
	}()
	for t := range b.tenants {
		id, err := b.db.Registry().InternTag("tenant", strconv.Itoa(t))
		if err != nil {
			return nil, err
		}
		b.tags = append(b.tags, id)
	}

	facts := len(b.base)
	r = &run{Revisions: b.revisions, Facts: facts, Rows: facts * b.revisions}
	start := time.Now()
	ids := make([]uint64, facts)
	for lo := 0; lo < facts; lo += 512 {
		var batch []*core.Edge
		for f := lo; f < min(lo+512, facts); f++ {
			ids[f] = b.db.NextEdgeID()
			e := b.edge(ids[f], f, b.base[f])
			e.ValidFrom, e.ValidTo = roundLen, core.CurrentValidTo
			batch = append(batch, e)
		}
		if err := b.db.Executor().IngestBatch(batch); err != nil {
			return nil, err
		}
	}
	r.InsertPerSec = float64(facts) / time.Since(start).Seconds()
	b.ids, b.vecs = [][]uint64{ids}, [][][]float32{b.base}

	// Facts change in a new random order each round. middle is the round that past queries ask
	// about, and middleCommit the moment it had been written.
	middle := (b.revisions - 1) / 2
	var middleCommit int64
	if middle == 0 {
		middleCommit = time.Now().UnixNano()
		time.Sleep(time.Millisecond)
	}
	var writing time.Duration
	for round := 1; round < b.revisions; round++ {
		ids, vecs := make([]uint64, facts), make([][]float32, facts)
		for f := range vecs {
			vecs[f] = nudge(b.rng, b.vecs[round-1][f], b.drift)
		}
		order := b.rng.Perm(facts)
		start := time.Now()
		for _, f := range order {
			ids[f] = b.db.NextEdgeID()
			next, err := b.db.Indexer().Supersede(b.ids[round-1][f], int64(round+1)*roundLen, func(*core.Edge) *core.Edge {
				return b.edge(ids[f], f, vecs[f])
			})
			if err != nil {
				return nil, err
			}
			if round == middle {
				middleCommit = next.CommitT
			}
		}
		writing += time.Since(start)
		b.ids, b.vecs = append(b.ids, ids), append(b.vecs, vecs)
	}
	if b.revisions > 1 {
		r.SupersedePerSec = float64(facts*(b.revisions-1)) / writing.Seconds()
	}

	if b.float {
		r.GraphNodes = b.db.Indexer().Vectors().FloatGraph().Nodes()
	} else {
		r.GraphNodes = b.db.Indexer().Vectors().Graph().Nodes()
	}

	last := b.revisions - 1
	now, then := int64(last+1)*roundLen+roundLen/2, int64(middle+1)*roundLen+roundLen/2
	type kind struct {
		name   string
		round  int
		tagged bool
		opts   engine.QueryOptions
		post   bool
		index  bool // search the vector index only, without loading the rows
	}
	kinds := []kind{{name: "now", round: last, opts: engine.QueryOptions{K: topK, ValidAt: now}},
		{name: "now, index only", round: last, index: true, opts: engine.QueryOptions{K: topK, ValidAt: now}},
		{name: "now, one tenant", round: last, tagged: true, opts: engine.QueryOptions{K: topK, ValidAt: now}}}
	if b.revisions > 1 {
		kinds = append(kinds,
			kind{name: "valid_at the past", round: middle, opts: engine.QueryOptions{K: topK, ValidAt: then}},
			kind{name: "as_of the past", round: middle, opts: engine.QueryOptions{K: topK, ValidAt: then, AsOf: middleCommit}},
			kind{name: fmt.Sprintf("now, post-filter x%d", oversample), round: last, post: true,
				opts: engine.QueryOptions{K: topK * oversample, ValidAt: vector.NoTemporalFilter}})
	}
	if b.export != "" {
		if err := b.exportRun(last, middle, now, then); err != nil {
			return nil, err
		}
	}
	for _, k := range kinds {
		search := func(q int) ([]uint64, error) {
			opts := k.opts
			if k.tagged {
				opts.Tags = []uint32{b.tags[q%b.tenants]}
			}
			if k.index {
				res, err := b.db.Indexer().VectorSearchAsOf(b.queries[q], opts.K, opts.ValidAt, opts.AsOf, opts.Tags)
				got := make([]uint64, len(res))
				for i, h := range res {
					got[i] = h.ID
				}
				return got, err
			}
			res, err := b.db.Executor().ExecuteSearch(b.queries[q], opts)
			if err != nil {
				return nil, err
			}
			var got []uint64
			for _, h := range res.Hits {
				if k.post && !h.Edge.IsValidAt(now) {
					continue
				}
				if got = append(got, h.Edge.ID); len(got) == topK {
					break
				}
			}
			return got, nil
		}
		for _, ef := range b.efs {
			if b.float {
				b.db.Indexer().Vectors().FloatGraph().EfSearch = ef
			} else {
				b.db.Indexer().Vectors().Graph().EfSearch = ef
			}
			res, err := b.measure(k.round, k.tagged, search)
			if err != nil {
				return nil, fmt.Errorf("%s: %w", k.name, err)
			}
			res.Name, res.Ef = k.name, ef
			r.Queries = append(r.Queries, *res)
		}
	}

	closed = true
	if err := b.db.Close(); err != nil {
		return nil, err
	}
	err = filepath.WalkDir(dir, func(_ string, d os.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		info, err := d.Info()
		if err == nil {
			r.DiskBytes += info.Size()
		}
		return err
	})
	return r, err
}

// measure runs every query one at a time for latency and recall, then all of them from several
// clients for throughput. The right answers are the facts' versions from the given round.
func (b *bench) measure(round int, tagged bool, search func(q int) ([]uint64, error)) (*result, error) {
	factOf := make(map[uint64]int, len(b.base))
	for f, id := range b.ids[round] {
		factOf[id] = f
	}
	res := &result{Live: len(b.base)}
	if tagged {
		res.Live /= b.tenants
	}
	want := min(topK, res.Live)
	// One pass to warm up, then the timed ones. The answers are checked afterwards, because the
	// exact scan would push the index out of the CPU caches between searches.
	answers := make([][]uint64, len(b.queries))
	for q := range b.queries {
		var err error
		if answers[q], err = search(q); err != nil {
			return nil, err
		}
	}
	lat := make([]float64, 0, timedPasses*len(b.queries))
	for range timedPasses {
		for q := range b.queries {
			start := time.Now()
			_, err := search(q)
			lat = append(lat, time.Since(start).Seconds()*1000)
			if err != nil {
				return nil, err
			}
		}
	}
	found, total := 0, 0
	truths := b.truth(round, tagged)
	for q, got := range answers {
		if len(got) < want {
			res.Short++
		}
		truth := truths[q]
		total += len(truth)
		for _, id := range got {
			f, ok := factOf[id]
			switch {
			case !ok || tagged && f%b.tenants != q%b.tenants:
				res.Wrong++
			case slices.Contains(truth, id):
				found++
			}
		}
	}
	res.Recall = float64(found) / float64(total)
	slices.Sort(lat)
	res.P50Ms, res.P99Ms = lat[len(lat)/2], lat[len(lat)*99/100]

	var next, done atomic.Int64
	var failed atomic.Pointer[error]
	var wg sync.WaitGroup
	start := time.Now()
	for range b.clients {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for time.Since(start) < 2*time.Second {
				if _, err := search(int(next.Add(1)) % len(b.queries)); err != nil {
					failed.Store(&err)
					return
				}
				done.Add(1)
			}
		}()
	}
	wg.Wait()
	if err := failed.Load(); err != nil {
		return nil, *err
	}
	res.QPS = float64(done.Load()) / time.Since(start).Seconds()
	return res, nil
}

// exact returns the IDs of the nearest versions from one round, by scanning them all.
func (b *bench) exact(q, round int, tagged bool) []uint64 {
	type cand struct {
		id  uint64
		sim float32
	}
	var best []cand // nearest first
	step, first := 1, 0
	if tagged {
		step, first = b.tenants, q%b.tenants
	}
	query := b.queries[q]
	for f := first; f < len(b.base); f += step {
		var sim float32
		for i, x := range b.vecs[round][f] {
			sim += x * query[i]
		}
		if len(best) == topK && sim <= best[topK-1].sim {
			continue
		}
		at, _ := slices.BinarySearchFunc(best, sim, func(c cand, s float32) int {
			if c.sim > s {
				return -1
			}
			return 1
		})
		best = slices.Insert(best, at, cand{b.ids[round][f], sim})
		best = best[:min(len(best), topK)]
	}
	ids := make([]uint64, len(best))
	for i, c := range best {
		ids[i] = c.id
	}
	return ids
}

func (r *run) print() {
	fmt.Printf("%d revisions of %d facts: %.0f inserts/s", r.Revisions, r.Facts, r.InsertPerSec)
	if r.SupersedePerSec > 0 {
		fmt.Printf(", %.0f supersedes/s", r.SupersedePerSec)
	}
	fmt.Printf(", %d graph nodes, %.0f MB on disk\n", r.GraphNodes, float64(r.DiskBytes)/1e6)
	fmt.Printf("  %-22s %4s %8s %9s %6s %6s %9s %9s %8s\n", "query", "ef", "live", "recall@10", "wrong", "short", "p50 ms", "p99 ms", "QPS")
	for _, q := range r.Queries {
		fmt.Printf("  %-22s %4d %8d %9.4f %6d %6d %9.3f %9.3f %8.0f\n", q.Name, q.Ef, q.Live, q.Recall, q.Wrong, q.Short, q.P50Ms, q.P99Ms, q.QPS)
	}
	fmt.Println()
}

func parseInts(list string) ([]int, error) {
	var out []int
	for _, s := range strings.Split(list, ",") {
		v, err := strconv.Atoi(strings.TrimSpace(s))
		if err != nil || v < 1 {
			return nil, fmt.Errorf("%q is not a positive number", s)
		}
		out = append(out, v)
	}
	return out, nil
}

func describeMachine() machine {
	m := machine{CPU: cpuName(), Cores: runtime.NumCPU(), OS: runtime.GOOS, Arch: runtime.GOARCH, Go: runtime.Version(), Commit: "unknown"}
	if info, ok := debug.ReadBuildInfo(); ok {
		dirty := false
		for _, s := range info.Settings {
			switch s.Key {
			case "vcs.revision":
				m.Commit = s.Value[:min(len(s.Value), 12)]
			case "vcs.modified":
				dirty = s.Value == "true"
			}
		}
		if dirty {
			m.Commit += "+changes"
		}
	}
	return m
}

// clustered returns vectors of length 1 gathered around random centers, as embeddings are.
func clustered(rng *rand.Rand, n, dims int) [][]float32 {
	centers := make([][]float32, 200)
	for i := range centers {
		centers[i] = nudge(rng, make([]float32, dims), 1)
	}
	out := make([][]float32, n)
	for i := range out {
		out[i] = nudge(rng, centers[rng.Intn(len(centers))], 0.8)
	}
	return out
}

// nudge moves v about dist in a random direction and scales the result to length 1.
func nudge(rng *rand.Rand, v []float32, dist float64) []float32 {
	out := make([]float32, len(v))
	for i := range v {
		out[i] = v[i] + float32(rng.NormFloat64()*dist/math.Sqrt(float64(len(v))))
	}
	normalize(out)
	return out
}

func normalize(v []float32) {
	var sum float64
	for _, x := range v {
		sum += float64(x) * float64(x)
	}
	if sum == 0 {
		return
	}
	for i := range v {
		v[i] = float32(float64(v[i]) / math.Sqrt(sum))
	}
}

// readFvecs reads up to n vectors and scales them to length 1.
func readFvecs(path string, n int) ([][]float32, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer func() { _ = f.Close() }()
	var out [][]float32
	for len(out) < n {
		var dims int32
		if err := binary.Read(f, binary.LittleEndian, &dims); err == io.EOF {
			break
		} else if err != nil {
			return nil, fmt.Errorf("%s: %w", path, err)
		}
		if dims < 1 || dims > 1<<16 || len(out) > 0 && int(dims) != len(out[0]) {
			return nil, fmt.Errorf("%s: vector %d has %d dimensions", path, len(out), dims)
		}
		v := make([]float32, dims)
		if err := binary.Read(f, binary.LittleEndian, v); err != nil {
			return nil, fmt.Errorf("%s: %w", path, err)
		}
		normalize(v)
		out = append(out, v)
	}
	return out, nil
}
