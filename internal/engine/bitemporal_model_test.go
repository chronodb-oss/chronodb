package engine

import (
	"errors"
	"fmt"
	"math"
	"math/rand"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"testing"

	"github.com/chronodb-oss/chronodb/internal/core"
	"github.com/chronodb-oss/chronodb/internal/index"
	"github.com/chronodb-oss/chronodb/internal/index/vector"
	"github.com/chronodb-oss/chronodb/internal/storage/badger"
)

// model is the obvious implementation of a bitemporal store: every belief ever held, in order.
type model map[uint64][]belief

type belief struct {
	since int64      // commit time
	edge  *core.Edge // nil: retracted
}

func (m model) at(id uint64, asOf int64) *core.Edge {
	var out *core.Edge
	for _, b := range m[id] {
		if asOf == 0 || b.since <= asOf {
			out = b.edge
		}
	}
	return out
}

func (m model) set(e *core.Edge) {
	c := *e
	m[e.ID] = append(m[e.ID], belief{e.CommitT, &c})
}

// check compares every read path with the model for one (validAt, asOf) pair.
func (m model) check(t *testing.T, db *DB, kid uint32, tags []uint32, validAt, asOf int64) {
	t.Helper()
	where := fmt.Sprintf("valid_at=%d as_of=%d", validAt, asOf)
	for tagIdx := -1; tagIdx < len(tags); tagIdx++ {
		opts := QueryOptions{K: 1000, ValidAt: validAt, AsOf: asOf}
		if tagIdx >= 0 {
			opts.Attributes = map[uint32]string{kid: string(rune('A' + tagIdx))}
		}
		want := map[uint64]*core.Edge{}
		for id := range m {
			e := m.at(id, asOf)
			if e != nil && len(e.Vector) > 0 && (validAt == vector.NoTemporalFilter || e.IsValidAt(validAt)) &&
				(tagIdx < 0 || slices.Contains(e.AttrIDs, tags[tagIdx])) {
				want[id] = e
			}
		}
		res, err := db.Executor().ExecuteSearch(unitX, opts)
		if err != nil {
			t.Fatalf("%s: search: %v", where, err)
		}
		if len(res.Hits) != len(want) {
			n := map[uint64]int{}
			for _, h := range res.Hits {
				n[h.Edge.ID]++
			}
			for id := range m {
				if w := want[id] != nil; n[id] > 1 || (n[id] == 1) != w {
					t.Errorf("edge %d returned %d times, wanted=%v; versions:", id, n[id], w)
					for _, b := range m[id] {
						t.Errorf("  since %d: %+v", b.since, b.edge)
					}
				}
			}
			t.Fatalf("%s tag=%d: %d hits, want %d", where, tagIdx, len(res.Hits), len(want))
		}
		last := float32(math.Inf(-1))
		for _, h := range res.Hits {
			if h.Distance < last {
				t.Fatalf("%s: hits are not ordered by distance", where)
			}
			last = h.Distance
			sameEdge(t, where+" search", h.Edge, want[h.Edge.ID])
		}
	}
	for id := range m {
		got, err := db.Executor().GetEdge(id, asOf)
		if err != nil && !errors.Is(err, badger.ErrEdgeNotFound) {
			t.Fatalf("%s: get %d: %v", where, id, err)
		}
		sameEdge(t, where+" get", got, m.at(id, asOf))
	}
	listed := map[uint64]*core.Edge{}
	var lastID uint64
	if err := db.Executor().StreamEdges(asOf, func(e *core.Edge) error {
		if e.ID <= lastID {
			t.Fatalf("%s: list yields edge %d after %d", where, e.ID, lastID)
		}
		lastID, listed[e.ID] = e.ID, e
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	for id := range m {
		sameEdge(t, where+" list", listed[id], m.at(id, asOf))
	}
	for node := uint64(1); node <= 4; node++ {
		for _, reverse := range []bool{false, true} {
			g := db.Indexer().Graph().AsOf(asOf)
			it := g.ForwardIter(node, validAt, 0)
			if reverse {
				it = g.ReverseIter(node, validAt, 0)
			}
			got := map[uint64]int{}
			for it.Next() {
				sameEdge(t, where+" graph", it.Edge(), m.at(it.Edge().ID, asOf))
				got[it.Edge().ID]++
			}
			if err := errors.Join(it.Err(), it.Close()); err != nil {
				t.Fatal(err)
			}
			for id := range m {
				want := 0
				if e := m.at(id, asOf); e != nil && (validAt == vector.NoTemporalFilter || e.IsValidAt(validAt)) &&
					((!reverse && e.Source == node) || (reverse && e.Target == node)) {
					want = 1
				}
				if got[id] != want {
					t.Fatalf("%s: node %d reverse=%v yields edge %d %d times, want %d", where, node, reverse, id, got[id], want)
				}
			}
		}
	}
}

func sameEdge(t *testing.T, where string, got, want *core.Edge) {
	t.Helper()
	if (got == nil) != (want == nil) {
		t.Fatalf("%s: got %+v, want %+v", where, got, want)
	}
	if got == nil {
		return
	}
	if got.ID != want.ID || got.Source != want.Source || got.Target != want.Target || got.Relation != want.Relation ||
		got.CommitT != want.CommitT || got.ValidFrom != want.ValidFrom || got.ValidTo != want.ValidTo ||
		!slices.Equal(got.Vector, want.Vector) || !slices.Equal(got.AttrIDs, want.AttrIDs) || string(got.Payload) != string(want.Payload) {
		t.Fatalf("%s:\n got %+v\nwant %+v", where, got, want)
	}
}

// Random writes, reopens, crashes and restores must be indistinguishable from the model, for
// the present and for every earlier transaction time.
func TestBitemporalMatchesModel(t *testing.T) {
	seeds := 8
	if testing.Short() {
		seeds = 2
	}
	for seed := range seeds {
		t.Run(fmt.Sprint(seed), func(t *testing.T) { runModel(t, rand.New(rand.NewSource(int64(seed)))) })
	}
}

func runModel(t *testing.T, r *rand.Rand) {
	dir := t.TempDir()
	db := openTestDB(t, dir)
	defer func() { closeTestDB(t, db) }()
	kid, tags := tenantTags(t, db, "A", "B", "C")
	m := model{}
	times := []int64{1}
	snaps := [][]byte{}
	snapPath := filepath.Join(dir, hnswSnapshotFile)

	random := func(id uint64) *core.Edge {
		e := &core.Edge{
			ID: id, Source: uint64(1 + r.Intn(4)), Target: uint64(1 + r.Intn(4)), Relation: uint16(r.Intn(3)),
			ValidFrom: int64(r.Intn(50)), ValidTo: core.CurrentValidTo, Payload: []byte{byte(r.Intn(256))},
		}
		if r.Intn(3) == 0 {
			e.ValidTo = e.ValidFrom + 1 + int64(r.Intn(50))
		}
		if r.Intn(8) > 0 {
			e.Vector = vector.QuantizeSQ8([]float32{r.Float32(), r.Float32(), r.Float32(), 1})
		}
		for _, tag := range tags {
			if r.Intn(3) == 0 {
				e.AttrIDs = append(e.AttrIDs, tag)
			}
		}
		return e
	}
	nextID := uint64(1000)
	for step := range 120 {
		id := uint64(1 + r.Intn(25))
		cur := m.at(id, 0)
		switch op := r.Intn(20); {
		case op < 8: // upsert, sometimes repeating an ID inside the batch
			batch := []*core.Edge{random(id), random(uint64(1 + r.Intn(25))), random(uint64(1 + r.Intn(25)))}
			if err := db.Executor().IngestBatch(batch); err != nil {
				t.Fatal(err)
			}
			final := map[uint64]*core.Edge{}
			for _, e := range batch {
				final[e.ID] = e
			}
			for _, e := range final {
				m.set(e)
			}
		case op < 12: // close
			to := int64(r.Intn(100))
			err := db.Indexer().CloseEdge(id, to)
			switch {
			case cur == nil:
				if !errors.Is(err, badger.ErrEdgeNotFound) {
					t.Fatalf("close of a missing edge: %v", err)
				}
			case to <= cur.ValidFrom:
				if !errors.Is(err, index.ErrInvalidInterval) {
					t.Fatalf("close before valid_from: %v", err)
				}
			case err != nil:
				t.Fatal(err)
			case to != cur.ValidTo:
				c := *cur
				c.ValidTo = to
				got, err := db.Executor().GetEdge(id, 0)
				if err != nil {
					t.Fatal(err)
				}
				c.CommitT = got.CommitT
				m.set(&c)
			}
		case op < 15: // supersede
			if cur == nil || cur.ValidTo <= cur.ValidFrom+1 {
				continue
			}
			at := cur.ValidFrom + 1
			nextID++
			next, err := db.Indexer().Supersede(id, at, func(*core.Edge) *core.Edge {
				e := random(nextID)
				e.ValidTo = 0
				return e
			})
			if err != nil {
				if cur.ValidTo == at && errors.Is(err, index.ErrInvalidInterval) {
					continue
				}
				t.Fatal(err)
			}
			if next.ValidFrom != at || next.ValidTo != cur.ValidTo {
				t.Fatalf("successor window [%d,%d), want [%d,%d)", next.ValidFrom, next.ValidTo, at, cur.ValidTo)
			}
			c := *cur
			c.ValidTo, c.CommitT = at, next.CommitT
			m.set(&c)
			m.set(next)
		case op < 16: // retract, keeping history
			ok, err := db.Indexer().RetractEdge(id)
			if err != nil || ok != (cur != nil) {
				t.Fatalf("retract: ok=%v err=%v", ok, err)
			}
			if ok {
				vs, err := db.Store().History(id)
				if err != nil {
					t.Fatal(err)
				}
				m[id] = append(m[id], belief{since: vs[len(vs)-1].SupersededT})
			}
		case op < 17: // erase
			if _, err := db.Executor().DeleteEdge(id); err != nil {
				t.Fatal(err)
			}
			delete(m, id)
		case op < 19: // reopen: clean, after a crash, or with a stale snapshot
			closeTestDB(t, db)
			b, err := os.ReadFile(snapPath)
			if err != nil {
				t.Fatal(err)
			}
			switch snaps = append(snaps, b); r.Intn(3) {
			case 0:
				if err := os.Remove(snapPath); err != nil {
					t.Fatal(err)
				}
			case 1:
				if err := os.WriteFile(snapPath, snaps[r.Intn(len(snaps))], 0o600); err != nil {
					t.Fatal(err)
				}
			}
			db = openTestDB(t, dir)
		default: // restore an old snapshot into the live database
			if len(snaps) == 0 {
				continue
			}
			f := filepath.Join(t.TempDir(), "old.snap")
			if err := os.WriteFile(f, snaps[r.Intn(len(snaps))], 0o600); err != nil {
				t.Fatal(err)
			}
			h, err := os.Open(f)
			if err != nil {
				t.Fatal(err)
			}
			if err := errors.Join(db.RestoreVectorSnapshot(h), h.Close()); err != nil {
				t.Fatal(err)
			}
		}
		for _, bs := range m {
			times = append(times, bs[len(bs)-1].since)
		}
		slices.Sort(times)
		times = slices.Compact(times)
		validAt := int64(r.Intn(110)) - 1 // -1 is NoTemporalFilter
		m.check(t, db, kid, tags, validAt, 0)
		if step%4 == 0 {
			m.check(t, db, kid, tags, validAt, times[r.Intn(len(times))]-int64(r.Intn(2)))
		}
	}
	r.Shuffle(len(times), func(i, j int) { times[i], times[j] = times[j], times[i] })
	for _, at := range times[:min(len(times), 25)] {
		m.check(t, db, kid, tags, vector.NoTemporalFilter, at)
	}
}

// Whatever a reader sees as of now, it must see again later, even with writes in flight.
func TestAsOfReadsAreRepeatable(t *testing.T) {
	db := openTestDB(t, t.TempDir())
	defer closeTestDB(t, db)
	stop := make(chan struct{})
	var writers, readers sync.WaitGroup
	for w := range 2 {
		writers.Add(1)
		go func() {
			defer writers.Done()
			r := rand.New(rand.NewSource(int64(w)))
			for {
				select {
				case <-stop:
					return
				default:
				}
				id := uint64(1 + r.Intn(40))
				var err error
				switch r.Intn(4) {
				case 0:
					err = db.Indexer().CloseEdge(id, 100+int64(r.Intn(100)))
					if errors.Is(err, badger.ErrEdgeNotFound) {
						err = nil
					}
				case 1:
					_, err = db.Indexer().RetractEdge(id)
				default:
					err = db.Executor().AddEdge(testEdge(id, []float32{1, r.Float32(), r.Float32(), 0}, 10, core.CurrentValidTo))
				}
				if err != nil {
					t.Error(err)
					return
				}
			}
		}()
	}
	type view struct {
		asOf int64
		hits map[uint64]int64
	}
	read := func(asOf int64) view {
		v := view{asOf, map[uint64]int64{}}
		res, err := db.Executor().ExecuteSearch(unitX, QueryOptions{K: 100, ValidAt: 50, AsOf: asOf})
		if err != nil {
			t.Error(err)
			return v
		}
		for _, h := range res.Hits {
			v.hits[h.Edge.ID] = h.Edge.CommitT
		}
		return v
	}
	views := make([][]view, 2)
	for i := range views {
		readers.Add(1)
		go func() {
			defer readers.Done()
			for range 60 {
				views[i] = append(views[i], read(core.NowCommitTime()))
			}
		}()
	}
	readers.Wait()
	close(stop)
	writers.Wait()
	for _, v := range slices.Concat(views...) {
		if again := read(v.asOf); fmt.Sprint(again.hits) != fmt.Sprint(v.hits) {
			t.Fatalf("as_of=%d changed its answer:\nfirst %v\nthen  %v", v.asOf, v.hits, again.hits)
		}
	}
	if _, err := db.Executor().GetEdge(1, core.NowCommitTime()+int64(1e12)); !errors.Is(err, index.ErrFutureAsOf) {
		t.Errorf("future as_of: %v, want ErrFutureAsOf", err)
	}
}
