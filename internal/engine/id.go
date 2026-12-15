package engine

import (
	"math"
	"sync"
)

// IDGen issues unique edge IDs (safe for concurrent callers).
// Explicit client IDs are tracked so auto-allocation can fill gaps and never
// permanently exhaust the space after a single MaxUint32 ingest.
type IDGen struct {
	mu   sync.Mutex
	next uint64 // next candidate to try for Next()
	used map[uint64]struct{}
}

// NewIDGen seeds the generator from existing edge IDs (may be empty).
func NewIDGen(existing []uint64) *IDGen {
	g := &IDGen{
		next: 1,
		used: make(map[uint64]struct{}, len(existing)),
	}
	var max uint64
	for _, id := range existing {
		if id == 0 || id > math.MaxUint32 {
			continue
		}
		g.used[id] = struct{}{}
		if id > max {
			max = id
		}
	}
	if max >= math.MaxUint32 {
		g.next = 1 // wrap and scan for gaps
	} else if max > 0 {
		g.next = max + 1
	}
	return g
}

// Next returns a new unique edge ID.
// Returns 0 if the uint32 ID space is exhausted (caller must treat as error).
func (g *IDGen) Next() uint64 {
	g.mu.Lock()
	defer g.mu.Unlock()
	if id := g.allocFrom(g.next); id != 0 {
		return id
	}
	return g.allocFrom(1)
}

func (g *IDGen) allocFrom(start uint64) uint64 {
	for id := start; id <= math.MaxUint32; id++ {
		if _, ok := g.used[id]; ok {
			continue
		}
		g.used[id] = struct{}{}
		if id < math.MaxUint32 {
			g.next = id + 1
		} else {
			g.next = 1
		}
		return id
	}
	return 0
}

// Observe records an explicit client ID so future Next() calls skip it.
// IDs above MaxUint32 are ignored so a rejected request cannot poison the generator.
func (g *IDGen) Observe(id uint64) {
	if id == 0 || id > math.MaxUint32 {
		return
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	g.used[id] = struct{}{}
	if id >= g.next && id < math.MaxUint32 {
		g.next = id + 1
	}
}

// Release frees an ID after deletion so it may be reused once the high-water
// range is exhausted (and immediately for gap-fill scans).
func (g *IDGen) Release(id uint64) {
	if id == 0 || id > math.MaxUint32 {
		return
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	delete(g.used, id)
}
