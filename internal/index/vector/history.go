package vector

import (
	"fmt"
	"iter"
	"slices"

	"github.com/RoaringBitmap/roaring"
	"github.com/chronodb-oss/chronodb/internal/core"
	"github.com/chronodb-oss/chronodb/internal/index/vector/hnsw"
	"github.com/chronodb-oss/chronodb/internal/storage/badger"
)

// The graph holds the vector of every edge's current version. Past versions live in a side
// table, so a search can also answer "as of commit time S".
//
// A close changes only the validity window, so the past version keeps sharing the graph's
// vector and costs one small record. When the vector itself changes, or the edge is retracted,
// the graph drops it; past versions that shared it then keep their own copy ("detached") and
// as-of searches scan those directly.

// View selects which version of each edge a search may see.
type View struct {
	ValidAt int64 // Unix seconds; NoTemporalFilter skips the valid-time check
	AsOf    int64 // Unix nanoseconds; 0 means the latest version
	// Members holds the edges whose current version carries every tag in Tags; nil means no
	// tag filter. Past versions are checked against Tags, since their tags may have differed.
	Members *roaring.Bitmap
	Tags    []uint32
}

type pastVersion struct {
	commitT, validFrom, validTo int64
	gone                        bool       // nothing searchable: retracted, or had no vector
	extra                       *pastExtra // nil when untagged and sharing the graph node
}

type pastExtra struct {
	tags []uint32
	vec  embedding
}

func (p *pastVersion) detached() bool { return p.extra != nil && p.extra.vec.dims() > 0 }

func (p *pastVersion) detach(v embedding) {
	if p.extra == nil {
		p.extra = &pastExtra{}
	}
	p.extra.vec = v
}

func (p *pastVersion) matches(v View) bool {
	if p.gone || (v.ValidAt != NoTemporalFilter && !core.ValidAt(p.validFrom, p.validTo, v.ValidAt)) {
		return false
	}
	for _, tag := range v.Tags {
		if p.extra == nil || !slices.Contains(p.extra.tags, tag) {
			return false
		}
	}
	return true
}

func newPast(e *core.Edge) pastVersion {
	p := pastVersion{commitT: e.CommitT, validFrom: e.ValidFrom, validTo: e.ValidTo}
	if len(e.AttrIDs) > 0 {
		p.extra = &pastExtra{tags: e.AttrIDs}
	}
	return p
}

func hasVector(e *core.Edge) bool { return len(e.Vector) > 0 || len(e.VectorFloat) > 0 }

// indexForm returns e's vector as this index stores it.
func (t *TemporalVectorIndex) indexForm(e *core.Edge) embedding {
	switch {
	case t.floatG != nil:
		return embedding{f32: e.VectorFloat}
	case len(e.Vector) > 0:
		return embedding{q8: e.Vector}
	}
	return embedding{q8: QuantizeSQ8(e.VectorFloat)}
}

// Apply makes e the current version of its edge. prev is the version it replaced, kept for
// as-of searches; pass nil when there is none.
func (t *TemporalVectorIndex) Apply(e, prev *core.Edge) error {
	t.mu.Lock()
	defer t.mu.Unlock()
	if err := t.checkLocked(e, t.dimsLocked()); err != nil {
		return err
	}
	if prev != nil && prev.CommitT < e.CommitT {
		t.pushPastLocked(prev)
	}
	next := t.indexForm(e)
	if old, ok := t.currentLocked(e.ID); ok {
		if next.equal(old) {
			t.setMetaLocked(e)
			return nil
		}
		t.detachPastLocked(e.ID, old)
		t.removeNodeLocked(e.ID)
	}
	switch {
	case next.dims() == 0:
		// Nothing in the graph carries the new commit time, so end the previous version here.
		t.markGoneLocked(e.ID, e.CommitT)
	case t.floatG != nil:
		t.floatG.Add(hnsw.MakeFloatNode(e.ID, next.f32))
	default:
		t.graph.Add(hnsw.MakeNode(e.ID, next.q8))
	}
	t.setMetaLocked(e)
	return nil
}

// Retract removes an edge from current results as of commitT. last is its final version.
func (t *TemporalVectorIndex) Retract(last *core.Edge, commitT int64) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.pushPastLocked(last)
	if v, ok := t.currentLocked(last.ID); ok {
		t.detachPastLocked(last.ID, v)
		t.removeNodeLocked(last.ID)
	}
	t.markGoneLocked(last.ID, commitT)
}

// markGoneLocked records that id has had nothing to search since commitT.
func (t *TemporalVectorIndex) markGoneLocked(id uint64, commitT int64) {
	t.past[id] = append(t.past[id], pastVersion{commitT: commitT, gone: true})
}

// pushPastLocked records e as superseded, still sharing the graph's vector.
func (t *TemporalVectorIndex) pushPastLocked(e *core.Edge) {
	if !hasVector(e) {
		return // marked gone when it was applied
	}
	p := newPast(e)
	if _, indexed := t.slotLocked(e.ID); !indexed {
		p.detach(t.indexForm(e))
		t.detached[e.ID] = struct{}{}
	}
	t.past[e.ID] = append(t.past[e.ID], p)
}

// detachPastLocked gives the past versions of id that share its vector in the graph a copy of
// their own, because the graph is about to drop it.
func (t *TemporalVectorIndex) detachPastLocked(id uint64, v embedding) {
	var own embedding
	past := t.past[id]
	for i := range past {
		if p := &past[i]; !p.gone && !p.detached() {
			if own.dims() == 0 {
				own = v.clone()
			}
			p.detach(own)
			t.detached[id] = struct{}{}
		}
	}
}

// LoadHistory installs the stored past versions of id, oldest first. Call it after the current
// version, if any, has been applied.
func (t *TemporalVectorIndex) LoadHistory(id uint64, rows []badger.VersionRow) {
	if len(rows) == 0 {
		return
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	current, shared := t.currentLocked(id)
	var v embedding // of the next newer version, when it does not share the graph's
	past := make([]pastVersion, len(rows))
	delete(t.detached, id)
	for i := len(rows) - 1; i >= 0; i-- {
		r := rows[i]
		if r.Retracted {
			past[i] = pastVersion{commitT: r.CommitT, gone: true}
			shared, v = false, embedding{}
			continue
		}
		past[i] = newPast(r.Edge)
		if !r.Compact {
			v = t.indexForm(r.Edge)
			shared = shared && v.equal(current)
		}
		switch {
		case shared:
		case v.dims() == 0:
			past[i].gone = true
		default:
			past[i].detach(v)
			t.detached[id] = struct{}{}
		}
	}
	// Applying a current version without a vector has already left its marker here.
	t.past[id] = append(past, t.past[id]...)
	if s, ok := t.slotLocked(id); ok {
		t.meta[s].firstCommitT = min(t.meta[s].firstCommitT, past[0].commitT)
	}
}

// Retain drops every indexed edge whose ID is not in keep.
func (t *TemporalVectorIndex) Retain(keep *roaring.Bitmap) {
	t.mu.Lock()
	defer t.mu.Unlock()
	var drop []uint64
	for id := range t.idsLocked() {
		if !keep.Contains(uint32(id)) {
			drop = append(drop, id)
		}
	}
	for _, id := range drop {
		t.removeNodeLocked(id)
	}
}

func (t *TemporalVectorIndex) idsLocked() iter.Seq[uint64] {
	if t.floatG != nil {
		return t.floatG.Keys()
	}
	return t.graph.Keys()
}

// pastAt returns the past version of id believed at asOf, or nil. t.mu must be held.
func (t *TemporalVectorIndex) pastAt(id uint64, asOf int64) *pastVersion {
	past := t.past[id]
	for i := len(past) - 1; i >= 0; i-- {
		if past[i].commitT <= asOf {
			return &past[i]
		}
	}
	return nil
}

// filterFor translates v into a filter on graph slots. t.mu must be held while it is in use.
func filterFor[T hnsw.Elem](t *TemporalVectorIndex, g *hnsw.Index[T], v View) hnsw.Filter {
	if v.AsOf == 0 && v.ValidAt == NoTemporalFilter && v.Members == nil {
		return hnsw.Filter{}
	}
	f := hnsw.Filter{Match: func(s uint32) bool {
		m := &t.meta[s]
		if v.AsOf != 0 && m.commitT > v.AsOf {
			if m.firstCommitT > v.AsOf {
				return false
			}
			p := t.pastAt(g.Key(s), v.AsOf)
			return p != nil && !p.detached() && p.matches(v)
		}
		if v.ValidAt != NoTemporalFilter && !core.ValidAt(m.validFrom, m.validTo, v.ValidAt) {
			return false
		}
		return v.Members == nil || v.Members.Contains(uint32(g.Key(s)))
	}}
	if v.AsOf != 0 {
		// Edges that changed since then need their past version.
		f.Slow = func(s uint32) bool {
			m := &t.meta[s]
			return m.commitT > v.AsOf && m.firstCommitT <= v.AsOf
		}
	}
	if v.AsOf == 0 && v.Members != nil {
		f.Size = int(v.Members.GetCardinality())
		f.Within = func(yield func(uint32) bool) {
			for it := v.Members.Iterator(); it.HasNext(); {
				if s, ok := g.Slot(uint64(it.Next())); ok && !yield(s) {
					return
				}
			}
		}
	}
	return f
}

// SearchView returns the k nearest edges visible in v.
func (t *TemporalVectorIndex) SearchView(q []float32, k int, v View) ([]SearchResult, error) {
	return t.search(q, QuantizeSQ8, k, v)
}

func (t *TemporalVectorIndex) search(q []float32, quantize func([]float32) []int8, k int, v View) ([]SearchResult, error) {
	if k <= 0 {
		return nil, nil
	}
	t.mu.RLock()
	defer t.mu.RUnlock()
	if d := t.dimsLocked(); d > 0 && len(q) != d {
		return nil, fmt.Errorf("vector: query dim %d != index dim %d", len(q), d)
	}
	if t.floatG != nil {
		return searchGraph(t, t.floatG, q, k, v, func(e embedding) []float32 { return e.f32 }), nil
	}
	return searchGraph(t, t.graph, quantize(q), k, v, func(e embedding) []int8 { return e.q8 }), nil
}

func searchGraph[T hnsw.Elem](t *TemporalVectorIndex, g *hnsw.Index[T], q []T, k int, v View, form func(embedding) []T) []SearchResult {
	top := topK{k: k}
	for _, r := range g.Search(q, k, filterFor(t, g, v)) {
		top.add(r.Key, r.Distance)
	}
	if v.AsOf == 0 {
		return top.best
	}
	for id := range t.detached {
		if s, ok := g.Slot(id); ok && t.meta[s].commitT <= v.AsOf {
			continue
		}
		p := t.pastAt(id, v.AsOf)
		if p == nil || !p.detached() || !p.matches(v) {
			continue
		}
		// An emptied index accepts a new dimension, so old vectors may have another one.
		if vec := form(p.extra.vec); len(vec) == len(q) {
			top.add(id, g.Distance(q, vec))
		}
	}
	return top.best
}

// topK keeps the k nearest results in ascending distance order.
type topK struct {
	k    int
	best []SearchResult
}

func (t *topK) add(id uint64, d float32) {
	if len(t.best) == t.k {
		if d >= t.best[t.k-1].Distance {
			return
		}
		t.best = t.best[:t.k-1]
	}
	t.best = append(t.best, SearchResult{ID: id, Distance: d})
	for i := len(t.best) - 1; i > 0 && t.best[i].Distance < t.best[i-1].Distance; i-- {
		t.best[i], t.best[i-1] = t.best[i-1], t.best[i]
	}
}
