package hnsw

import (
	"bufio"
	"encoding/binary"
	"errors"
	"fmt"
	"hash/crc32"
	"io"
)

// A snapshot is a dump of the index's arrays, little-endian:
//
//	header and its CRC-32
//	by slot: keys, states, parents, upper-layer counts
//	upper-layer links, base-layer links, vectors
//	CRC-32 of everything after the header
//
// Link counts and slots are checked on import as well, so a damaged or hostile file yields an
// error rather than a panic in a later search.

const snapshotMagic = "CHv3"

// ErrSnapshotFormat is returned for data that is not a snapshot in the current format. Formats
// up to CHv2/CHvf held a different graph and are not read.
var ErrSnapshotFormat = errors.New("hnsw: not a CHv3 snapshot")

type snapshotHeader struct {
	Magic  [4]byte
	Elem   uint8 // bytes per vector component: 1 for int8, 4 for float32
	Metric Metric
	_      uint16
	M      uint32
	Dims   uint32
	Slots  uint32
	Entry  uint32
}

func elemSize[T Elem]() uint8 {
	var zero T
	return uint8(binary.Size(zero))
}

// WriteSnapshot writes the index to w. It only reads the index.
func (g *Index[T]) WriteSnapshot(w io.Writer) error {
	buf := bufio.NewWriterSize(w, 1<<20)
	h := snapshotHeader{
		Elem: elemSize[T](), Metric: g.space.metric, M: uint32(g.M),
		Dims: uint32(g.dims), Slots: uint32(len(g.keys)), Entry: g.entry,
	}
	copy(h.Magic[:], snapshotMagic)
	if err := writeSummed(buf, h); err != nil {
		return err
	}
	levels := make([]uint8, len(g.keys))
	var upper []uint32
	for s, links := range g.upper {
		levels[s] = uint8(g.level(uint32(s)))
		upper = append(upper, links...)
	}
	parts := []any{g.keys, g.state, g.parent, levels, upper}
	for _, c := range g.base.used() {
		parts = append(parts, c)
	}
	for _, c := range g.vecs.used() {
		parts = append(parts, c)
	}
	if err := writeSummed(buf, parts...); err != nil {
		return err
	}
	return buf.Flush()
}

// writeSummed writes parts followed by their CRC-32.
func writeSummed(w io.Writer, parts ...any) error {
	sum := crc32.NewIEEE()
	out := io.MultiWriter(w, sum)
	for _, p := range parts {
		if err := binary.Write(out, binary.LittleEndian, p); err != nil {
			return err
		}
	}
	return binary.Write(w, binary.LittleEndian, sum.Sum32())
}

// ReadSnapshot reads an index written by WriteSnapshot. Exactly one of the results is set,
// depending on the vector type. The caller sets EfConstruction and EfSearch.
func ReadSnapshot(r io.Reader) (*Graph, *FloatGraph, error) {
	br := bufio.NewReaderSize(r, 1<<20)
	if magic, err := br.Peek(len(snapshotMagic)); err != nil || string(magic) != snapshotMagic {
		return nil, nil, ErrSnapshotFormat
	}
	var h snapshotHeader
	sum := crc32.NewIEEE()
	if err := binary.Read(io.TeeReader(br, sum), binary.LittleEndian, &h); err != nil {
		return nil, nil, fmt.Errorf("hnsw: snapshot header: %w", err)
	}
	if err := checkSum(br, sum.Sum32()); err != nil {
		return nil, nil, err
	}
	if h.Metric > MetricL2 || h.M < 2 || h.M > 1<<12 || h.Dims > 1<<20 || (h.Slots > 0) != (h.Dims > 0) {
		return nil, nil, errors.New("hnsw: snapshot header out of range")
	}
	switch h.Elem {
	case elemSize[int8]():
		g, err := readBody[int8](br, h)
		return g, nil, err
	case elemSize[float32]():
		g, err := readBody[float32](br, h)
		return nil, g, err
	}
	return nil, nil, fmt.Errorf("hnsw: snapshot has unknown vector type %d", h.Elem)
}

func checkSum(r io.Reader, got uint32) error {
	var want uint32
	if err := binary.Read(r, binary.LittleEndian, &want); err != nil {
		return fmt.Errorf("hnsw: snapshot checksum: %w", err)
	}
	if got != want {
		return errors.New("hnsw: snapshot checksum mismatch")
	}
	return nil
}

func readBody[T Elem](br io.Reader, h snapshotHeader) (*Index[T], error) {
	g := New[T](h.Metric)
	g.M = int(h.M)
	if h.Slots == 0 {
		return g, checkSum(br, crc32.ChecksumIEEE(nil))
	}
	g.setDims(int(h.Dims))
	sum := crc32.NewIEEE()
	r := &sliceReader{r: io.TeeReader(br, sum)}
	n := int(h.Slots)
	g.keys = readSlice[uint64](r, n)
	g.state = readSlice[uint8](r, n)
	g.parent = readSlice[uint32](r, n)
	levels := readSlice[uint8](r, n)
	if r.err != nil {
		return nil, r.err
	}
	g.upper = make([][]uint32, n)
	for s, l := range levels {
		if l > 0 {
			g.upper[s] = readSlice[uint32](r, int(l)*(g.M+1))
		}
	}
	readRows(r, &g.base, n)
	readRows(r, &g.vecs, n)
	if r.err != nil {
		return nil, r.err
	}
	if err := checkSum(br, sum.Sum32()); err != nil {
		return nil, err
	}
	g.entry = h.Entry
	return g, g.restore()
}

// sliceReader remembers the first error, so that a run of reads can be checked once.
type sliceReader struct {
	r   io.Reader
	err error
}

// readSlice reads n elements a block at a time, so a false n fails before it allocates much.
func readSlice[T any](r *sliceReader, n int) []T {
	var out []T
	for len(out) < n && r.err == nil {
		block := make([]T, min(n-len(out), 1<<16))
		if err := binary.Read(r.r, binary.LittleEndian, block); err != nil {
			r.err = fmt.Errorf("hnsw: snapshot body: %w", err)
		}
		if out == nil {
			out = block
		} else {
			out = append(out, block...)
		}
	}
	return out
}

func readRows[T any](r *sliceReader, c *chunked[T], rows int) {
	for c.rows < rows && r.err == nil {
		c.grow()
		c.rows = min(rows, c.rows-1+1<<c.shift)
		used := c.used()
		if err := binary.Read(r.r, binary.LittleEndian, used[len(used)-1]); err != nil {
			r.err = fmt.Errorf("hnsw: snapshot body: %w", err)
		}
	}
}

// restore checks the arrays read from a snapshot and derives everything else from them.
func (g *Index[T]) restore() error {
	errCorrupt := errors.New("hnsw: snapshot is inconsistent")
	n := uint32(len(g.keys))
	isNode := func(s uint32) bool {
		return s < n && g.state[s]&stateUsed != 0 && g.state[s]&stateChild == 0
	}
	g.scale = make([]float32, n)
	for s := range n {
		// A sweep that was under way starts over. Groups are rebuilt from their members.
		g.state[s] &= stateUsed | stateLive | stateChild
		st := g.state[s]
		if st&stateUsed == 0 {
			if st != 0 {
				return errCorrupt
			}
			g.free = append(g.free, s)
			continue
		}
		g.scale[s] = g.space.scale(g.vec(s))
		if st&stateLive != 0 {
			if _, dup := g.slots[g.keys[s]]; dup {
				return errCorrupt
			}
			g.slots[g.keys[s]] = s
		} else if st&stateChild != 0 {
			return errCorrupt
		}
		if st&stateChild == 0 {
			g.nodes++
			g.maxLevel = max(g.maxLevel, g.level(s))
		}
	}
	if len(g.slots) == 0 || !isNode(g.entry) || g.level(g.entry) != g.maxLevel {
		return errCorrupt
	}
	for s := range n {
		if g.state[s]&stateUsed == 0 {
			continue
		}
		if g.state[s]&stateChild != 0 {
			p := g.parent[s]
			if !isNode(p) {
				return errCorrupt
			}
			g.join(s, scored{p, g.between(s, p)})
			continue
		}
		for l := range g.level(s) + 1 {
			if int(g.row(s, l)[0]) > g.maxLinks(l) {
				return errCorrupt
			}
			for _, x := range g.links(s, l) {
				if x == s || !isNode(x) || g.level(x) < l {
					return errCorrupt
				}
			}
		}
	}
	for s := range n {
		if isNode(s) && !g.linkable(s) {
			g.dead++
		}
	}
	return nil
}
