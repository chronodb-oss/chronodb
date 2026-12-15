package hnsw

import (
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"hash/crc32"
	"io"
	"slices"
)

func floatDistanceFromMetric(m DistanceMetric) (FloatDistanceFunc, DistanceMetric) {
	switch m {
	case MetricL2:
		return EuclideanFloat32, MetricL2
	default:
		return CosineFloat32, MetricCosine
	}
}

func topFloatEntryKey(g *FloatGraph) uint64 {
	if len(g.layers) == 0 {
		return 0
	}
	top := g.layers[len(g.layers)-1]
	if top == nil || len(top.nodes) == 0 {
		return 0
	}
	e := top.entry()
	if e == nil {
		return 0
	}
	return e.Key
}

func floatNeighborKeysSorted(n *floatLayerNode) []uint64 {
	if n == nil || len(n.neighbors) == 0 {
		return nil
	}
	keys := make([]uint64, len(n.neighbors))
	for i, ref := range n.neighbors {
		keys[i] = ref.key
	}
	return keys
}

// ExportSnapshot writes a v2 binary snapshot for float32 vectors (magic CHvf).
func (g *FloatGraph) ExportSnapshot(w io.Writer, lastCommitT int64) error {
	if g.Distance == nil {
		return errors.New("hnsw: FloatGraph.Distance must be set before ExportSnapshot")
	}
	numLayers := uint32(len(g.layers))
	var numNodes uint32
	var dims uint32
	if numLayers > 0 && g.layers[0] != nil {
		numNodes = uint32(g.layers[0].size())
		if n := g.layers[0].entry(); n != nil {
			dims = uint32(len(n.Value))
		}
	}
	h := SnapshotHeader{
		Version:     snapshotVersion,
		Metric:      g.Metric,
		M:           g.M,
		EfSearch:    g.EfSearch,
		Ml:          g.Ml,
		Dims:        dims,
		NumLayers:   numLayers,
		NumNodes:    numNodes,
		EntryKey:    topFloatEntryKey(g),
		LastCommitT: lastCommitT,
	}
	if err := writeHeaderMagic(w, snapshotMagicFloat, h); err != nil {
		return err
	}
	if numLayers == 0 {
		return nil
	}
	for li := 0; li < len(g.layers); li++ {
		if err := writeFloatLayer(w, g, li); err != nil {
			return err
		}
	}
	return nil
}

func writeFloatLayer(w io.Writer, g *FloatGraph, layerIdx int) error {
	lay := g.layers[layerIdx]
	var keys []uint64
	for k := range lay.nodes {
		keys = append(keys, k)
	}
	slices.Sort(keys)

	var payload bytes.Buffer
	if err := binary.Write(&payload, binary.BigEndian, uint32(len(keys))); err != nil {
		return err
	}
	base := g.layers[0]
	for _, key := range keys {
		node := lay.nodes[key]
		if err := binary.Write(&payload, binary.BigEndian, key); err != nil {
			return err
		}
		if layerIdx == 0 {
			bn := base.nodes[key]
			if bn == nil {
				return fmt.Errorf("hnsw: missing base float node %d", key)
			}
			dim := uint32(len(bn.Value))
			if err := binary.Write(&payload, binary.BigEndian, dim); err != nil {
				return err
			}
			for _, v := range bn.Value {
				if err := binary.Write(&payload, binary.BigEndian, v); err != nil {
					return err
				}
			}
		}
		nbs := floatNeighborKeysSorted(node)
		if err := binary.Write(&payload, binary.BigEndian, uint32(len(nbs))); err != nil {
			return err
		}
		for _, nk := range nbs {
			if err := binary.Write(&payload, binary.BigEndian, nk); err != nil {
				return err
			}
		}
	}
	pbytes := payload.Bytes()
	sum := crc32.ChecksumIEEE(pbytes)
	var lenBuf [4]byte
	binary.BigEndian.PutUint32(lenBuf[:], uint32(len(pbytes)))
	if _, err := w.Write(lenBuf[:]); err != nil {
		return err
	}
	if _, err := w.Write(pbytes); err != nil {
		return err
	}
	var crcb [4]byte
	binary.BigEndian.PutUint32(crcb[:], sum)
	_, err := w.Write(crcb[:])
	return err
}

type floatLayerRec struct {
	key       uint64
	neighbors []uint64
}

// ImportFloatSnapshot reads a CHvf snapshot and reconstructs a FloatGraph.
func ImportFloatSnapshot(r io.Reader) (*FloatGraph, SnapshotHeader, error) {
	h, magic, err := readHeader(r)
	if err != nil {
		return nil, SnapshotHeader{}, err
	}
	if magic != snapshotMagicFloat {
		return nil, h, fmt.Errorf("hnsw: expected %s float snapshot, got %q", snapshotMagicFloat, magic)
	}
	if h.Version != snapshotVersion {
		return nil, h, fmt.Errorf("hnsw: unsupported snapshot version %d", h.Version)
	}
	dist, metric := floatDistanceFromMetric(h.Metric)
	g := NewFloatGraph()
	g.M = h.M
	g.EfSearch = h.EfSearch
	g.Ml = h.Ml
	g.Distance = dist
	g.Metric = metric
	g.Rng = defaultRand()

	if h.NumLayers == 0 {
		return g, h, nil
	}

	g.layers = make([]*floatLayer, h.NumLayers)
	for i := range g.layers {
		g.layers[i] = &floatLayer{nodes: make(map[uint64]*floatLayerNode, 1024)}
	}

	var vecBacking []float32
	if h.NumNodes > 0 && h.Dims > 0 {
		vecBacking = make([]float32, uint64(h.NumNodes)*uint64(h.Dims))
	}

	for li := 0; li < int(h.NumLayers); li++ {
		if err := importFloatLayer(r, g, li, vecBacking, h.Dims); err != nil {
			return nil, h, err
		}
	}

	return g, h, nil
}

func importFloatLayer(r io.Reader, g *FloatGraph, layerIdx int, vecBacking []float32, globalDims uint32) error {
	var plen uint32
	if err := binary.Read(r, binary.BigEndian, &plen); err != nil {
		return err
	}
	raw := make([]byte, plen)
	if _, err := io.ReadFull(r, raw); err != nil {
		return err
	}
	var crc uint32
	if err := binary.Read(r, binary.BigEndian, &crc); err != nil {
		return err
	}
	if crc32.ChecksumIEEE(raw) != crc {
		return fmt.Errorf("hnsw: float layer %d CRC mismatch", layerIdx)
	}

	br := bytes.NewReader(raw)
	var ncount uint32
	if err := binary.Read(br, binary.BigEndian, &ncount); err != nil {
		return err
	}

	lay := g.layers[layerIdx]
	base := g.layers[0]
	recs := make([]floatLayerRec, 0, ncount)

	for i := uint32(0); i < ncount; i++ {
		var key uint64
		if err := binary.Read(br, binary.BigEndian, &key); err != nil {
			return err
		}
		var vec []float32
		if layerIdx == 0 {
			var dim uint32
			if err := binary.Read(br, binary.BigEndian, &dim); err != nil {
				return err
			}
			if dim != globalDims {
				return fmt.Errorf("hnsw: float dim mismatch %d vs header %d", dim, globalDims)
			}
			off := int(i) * int(dim)
			vec = vecBacking[off : off+int(dim)]
			for j := range vec {
				if err := binary.Read(br, binary.BigEndian, &vec[j]); err != nil {
					return err
				}
			}
		} else {
			bn, ok := base.nodes[key]
			if !ok {
				return fmt.Errorf("hnsw: upper float layer key %d not in base", key)
			}
			vec = bn.Value
		}
		var nbCount uint32
		if err := binary.Read(br, binary.BigEndian, &nbCount); err != nil {
			return err
		}
		nbs := make([]uint64, nbCount)
		for j := range nbs {
			if err := binary.Read(br, binary.BigEndian, &nbs[j]); err != nil {
				return err
			}
		}
		ln := &floatLayerNode{FloatNode: FloatNode{Key: key, Value: vec}}
		lay.nodes[key] = ln
		recs = append(recs, floatLayerRec{key: key, neighbors: nbs})
	}

	for _, rec := range recs {
		ln := lay.nodes[rec.key]
		if len(rec.neighbors) == 0 {
			continue
		}
		refs := make([]floatNeighborRef, 0, len(rec.neighbors))
		for _, nk := range rec.neighbors {
			nb := lay.nodes[nk]
			if nb == nil {
				return fmt.Errorf("hnsw: missing float neighbor %d for %d in layer %d", nk, rec.key, layerIdx)
			}
			refs = append(refs, floatNeighborRef{key: nk, node: nb})
		}
		slices.SortFunc(refs, func(a, b floatNeighborRef) int {
			if a.key < b.key {
				return -1
			}
			if a.key > b.key {
				return 1
			}
			return 0
		})
		ln.neighbors = refs
	}
	return nil
}
