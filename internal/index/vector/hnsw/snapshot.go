package hnsw

// Snapshot on-disk encoding uses binary.BigEndian for all multi-byte fields.

import (
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"hash/crc32"
	"io"
	"math"
	"slices"
)

// Snapshot v2 magic and header layout (mmap-friendly fixed prefix).
const (
	snapshotMagic      = "CHv2" // int8 / SQ8 graph
	snapshotMagicFloat = "CHvf" // float32 graph (same header layout as CHv2)
	snapshotVersion    = uint16(1)
	headerSize         = 56
	headerCRCOffset    = 52
)

// SnapshotHeader is the fixed 56-byte file prefix (last 4 bytes = CRC32 of [0:52)).
type SnapshotHeader struct {
	Version     uint16
	Metric      DistanceMetric
	M           int
	EfSearch    int
	Ml          float64
	Dims        uint32
	NumLayers   uint32
	NumNodes    uint32 // base-layer count
	EntryKey    uint64 // top-layer search entry
	LastCommitT int64
}

func metricByte(m DistanceMetric) byte {
	if m == 0 {
		return byte(MetricCosine)
	}
	return byte(m)
}

func distanceFromMetric(m DistanceMetric) (DistanceFunc, DistanceMetric) {
	switch m {
	case MetricL2:
		return EuclideanDistance, MetricL2
	default:
		return CosineDistance, MetricCosine
	}
}

func topEntryKey(g *Graph) uint64 {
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

func writeHeader(w io.Writer, h SnapshotHeader) error {
	return writeHeaderMagic(w, snapshotMagic, h)
}

func writeHeaderMagic(w io.Writer, magic string, h SnapshotHeader) error {
	if len(magic) != 4 {
		panic("hnsw: snapshot magic must be 4 bytes")
	}
	var buf [headerSize]byte
	copy(buf[0:4], magic)
	binary.BigEndian.PutUint16(buf[4:6], h.Version)
	buf[6] = metricByte(h.Metric)
	buf[7] = 0
	binary.BigEndian.PutUint32(buf[8:12], uint32(h.M))
	binary.BigEndian.PutUint32(buf[12:16], uint32(h.EfSearch))
	binary.BigEndian.PutUint64(buf[16:24], math.Float64bits(h.Ml))
	binary.BigEndian.PutUint32(buf[24:28], h.Dims)
	binary.BigEndian.PutUint32(buf[28:32], h.NumLayers)
	binary.BigEndian.PutUint32(buf[32:36], h.NumNodes)
	binary.BigEndian.PutUint64(buf[36:44], h.EntryKey)
	binary.BigEndian.PutUint64(buf[44:52], uint64(h.LastCommitT))
	sum := crc32.ChecksumIEEE(buf[0:headerCRCOffset])
	binary.BigEndian.PutUint32(buf[headerCRCOffset:headerSize], sum)
	_, err := w.Write(buf[:])
	return err
}

func readHeader(r io.Reader) (SnapshotHeader, string, error) {
	var buf [headerSize]byte
	if _, err := io.ReadFull(r, buf[:]); err != nil {
		return SnapshotHeader{}, "", err
	}
	m := string(buf[0:4])
	if m != snapshotMagic && m != snapshotMagicFloat {
		return SnapshotHeader{}, m, fmt.Errorf("hnsw: bad snapshot magic %q", m)
	}
	want := binary.BigEndian.Uint32(buf[headerCRCOffset:headerSize])
	got := crc32.ChecksumIEEE(buf[0:headerCRCOffset])
	if want != got {
		return SnapshotHeader{}, m, fmt.Errorf("hnsw: header CRC mismatch")
	}
	h := SnapshotHeader{
		Version:     binary.BigEndian.Uint16(buf[4:6]),
		Metric:      DistanceMetric(buf[6]),
		M:           int(binary.BigEndian.Uint32(buf[8:12])),
		EfSearch:    int(binary.BigEndian.Uint32(buf[12:16])),
		Ml:          math.Float64frombits(binary.BigEndian.Uint64(buf[16:24])),
		Dims:        binary.BigEndian.Uint32(buf[24:28]),
		NumLayers:   binary.BigEndian.Uint32(buf[28:32]),
		NumNodes:    binary.BigEndian.Uint32(buf[32:36]),
		EntryKey:    binary.BigEndian.Uint64(buf[36:44]),
		LastCommitT: int64(binary.BigEndian.Uint64(buf[44:52])),
	}
	return h, m, nil
}

// ExportSnapshot writes the full v2 binary snapshot (header + layers with CRC).
func (g *Graph) ExportSnapshot(w io.Writer, lastCommitT int64) error {
	if g.Distance == nil {
		return errors.New("hnsw: Distance must be set before ExportSnapshot")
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
		EntryKey:    topEntryKey(g),
		LastCommitT: lastCommitT,
	}
	if err := writeHeader(w, h); err != nil {
		return err
	}
	if numLayers == 0 {
		return nil
	}
	// Base layer first so import can attach upper-layer vectors from base nodes.
	for li := 0; li < len(g.layers); li++ {
		if err := writeLayer(w, g, li); err != nil {
			return err
		}
	}
	return nil
}

func writeLayer(w io.Writer, g *Graph, layerIdx int) error {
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
				return fmt.Errorf("hnsw: missing base node %d", key)
			}
			dim := uint32(len(bn.Value))
			if err := binary.Write(&payload, binary.BigEndian, dim); err != nil {
				return err
			}
			for _, b := range bn.Value {
				payload.WriteByte(byte(b))
			}
		}
		nbs := neighborKeysSorted(node)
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

func neighborKeysSorted(n *layerNode) []uint64 {
	if n == nil || len(n.neighbors) == 0 {
		return nil
	}
	keys := make([]uint64, len(n.neighbors))
	for i, ref := range n.neighbors {
		keys[i] = ref.key
	}
	return keys
}

type layerRec struct {
	key       uint64
	neighbors []uint64
}

// ImportSnapshot reads a v2 snapshot and reconstructs the graph.
func ImportSnapshot(r io.Reader) (*Graph, SnapshotHeader, error) {
	h, magic, err := readHeader(r)
	if err != nil {
		return nil, SnapshotHeader{}, err
	}
	if magic != snapshotMagic {
		return nil, h, fmt.Errorf("hnsw: expected %s int8 snapshot, got %q (use ImportFloatSnapshot for float32)", snapshotMagic, magic)
	}
	if h.Version != snapshotVersion {
		return nil, h, fmt.Errorf("hnsw: unsupported snapshot version %d", h.Version)
	}
	dist, metric := distanceFromMetric(h.Metric)
	g := NewGraph()
	g.M = h.M
	g.EfSearch = h.EfSearch
	g.Ml = h.Ml
	g.Distance = dist
	g.Metric = metric
	g.Rng = defaultRand()

	if h.NumLayers == 0 {
		return g, h, nil
	}

	g.layers = make([]*layer, h.NumLayers)
	for i := range g.layers {
		g.layers[i] = &layer{nodes: make(map[uint64]*layerNode, 1024)}
	}

	var vecBacking []int8
	if h.NumNodes > 0 && h.Dims > 0 {
		vecBacking = make([]int8, uint64(h.NumNodes)*uint64(h.Dims))
	}

	for li := 0; li < int(h.NumLayers); li++ {
		if err := importLayer(r, g, li, vecBacking, h.Dims); err != nil {
			return nil, h, err
		}
	}

	return g, h, nil
}

func importLayer(r io.Reader, g *Graph, layerIdx int, vecBacking []int8, globalDims uint32) error {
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
		return fmt.Errorf("hnsw: layer %d CRC mismatch", layerIdx)
	}

	br := bytes.NewReader(raw)
	var ncount uint32
	if err := binary.Read(br, binary.BigEndian, &ncount); err != nil {
		return err
	}

	lay := g.layers[layerIdx]
	base := g.layers[0]
	recs := make([]layerRec, 0, ncount)

	for i := uint32(0); i < ncount; i++ {
		var key uint64
		if err := binary.Read(br, binary.BigEndian, &key); err != nil {
			return err
		}
		var vec []int8
		if layerIdx == 0 {
			var dim uint32
			if err := binary.Read(br, binary.BigEndian, &dim); err != nil {
				return err
			}
			if dim != globalDims {
				return fmt.Errorf("hnsw: dim mismatch %d vs header %d", dim, globalDims)
			}
			off := int(i) * int(dim)
			vec = vecBacking[off : off+int(dim)]
			tmp := make([]byte, dim)
			if _, err := io.ReadFull(br, tmp); err != nil {
				return err
			}
			for j := range vec {
				vec[j] = int8(tmp[j])
			}
		} else {
			bn, ok := base.nodes[key]
			if !ok {
				return fmt.Errorf("hnsw: upper layer key %d not in base", key)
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
		ln := &layerNode{Node: Node{Key: key, Value: vec}}
		lay.nodes[key] = ln
		recs = append(recs, layerRec{key: key, neighbors: nbs})
	}

	for _, rec := range recs {
		ln := lay.nodes[rec.key]
		if len(rec.neighbors) == 0 {
			continue
		}
		refs := make([]layerNeighborRef, 0, len(rec.neighbors))
		for _, nk := range rec.neighbors {
			nb := lay.nodes[nk]
			if nb == nil {
				return fmt.Errorf("hnsw: missing neighbor %d for %d in layer %d", nk, rec.key, layerIdx)
			}
			refs = append(refs, layerNeighborRef{key: nk, node: nb})
		}
		slices.SortFunc(refs, func(a, b layerNeighborRef) int {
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
