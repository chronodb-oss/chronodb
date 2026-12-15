package hnsw

import "sync"

// Pooled backing slices for HNSW hot paths (search heaps, result buffers, prune candidates).

var floatSearchCandPool = sync.Pool{
	New: func() any {
		s := make([]floatSearchCandidate, 0, 512)
		return &s
	},
}

func borrowFloatSearchCand(minCap int) []floatSearchCandidate {
	v := floatSearchCandPool.Get()
	if v == nil {
		return make([]floatSearchCandidate, 0, intMax2(minCap, 256))
	}
	p := v.(*[]floatSearchCandidate)
	s := *p
	if cap(s) < minCap {
		return make([]floatSearchCandidate, 0, minCap)
	}
	return s[:0]
}

func releaseFloatSearchCand(buf []floatSearchCandidate) {
	if cap(buf) < 256 {
		return
	}
	p := buf[:0]
	floatSearchCandPool.Put(&p)
}

var searchCandPool = sync.Pool{
	New: func() any {
		s := make([]searchCandidate, 0, 512)
		return &s
	},
}

func borrowSearchCand(minCap int) []searchCandidate {
	v := searchCandPool.Get()
	if v == nil {
		return make([]searchCandidate, 0, intMax2(minCap, 256))
	}
	p := v.(*[]searchCandidate)
	s := *p
	if cap(s) < minCap {
		return make([]searchCandidate, 0, minCap)
	}
	return s[:0]
}

func releaseSearchCand(buf []searchCandidate) {
	if cap(buf) < 256 {
		return
	}
	p := buf[:0]
	searchCandPool.Put(&p)
}

// floatPrunePool backs the diverse-neighbor pruning candidate list in addNeighbor (float).
var floatPrunePool = sync.Pool{
	New: func() any {
		s := make([]floatPruneCand, 0, 32)
		return &s
	},
}

type floatPruneCand struct {
	node *floatLayerNode
	d    float32
}

func borrowFloatPruneCand(minCap int) []floatPruneCand {
	v := floatPrunePool.Get()
	if v == nil {
		return make([]floatPruneCand, 0, intMax2(minCap, 16))
	}
	p := v.(*[]floatPruneCand)
	s := *p
	if cap(s) < minCap {
		return make([]floatPruneCand, 0, minCap)
	}
	return s[:0]
}

func releaseFloatPruneCand(buf []floatPruneCand) {
	if cap(buf) < 16 {
		return
	}
	p := buf[:0]
	floatPrunePool.Put(&p)
}

var int8PrunePool = sync.Pool{
	New: func() any {
		s := make([]int8PruneCand, 0, 32)
		return &s
	},
}

type int8PruneCand struct {
	node *layerNode
	d    float32
}

func borrowInt8PruneCand(minCap int) []int8PruneCand {
	v := int8PrunePool.Get()
	if v == nil {
		return make([]int8PruneCand, 0, intMax2(minCap, 16))
	}
	p := v.(*[]int8PruneCand)
	s := *p
	if cap(s) < minCap {
		return make([]int8PruneCand, 0, minCap)
	}
	return s[:0]
}

func releaseInt8PruneCand(buf []int8PruneCand) {
	if cap(buf) < 16 {
		return
	}
	p := buf[:0]
	int8PrunePool.Put(&p)
}

func intMax2(a, b int) int {
	if a > b {
		return a
	}
	return b
}
