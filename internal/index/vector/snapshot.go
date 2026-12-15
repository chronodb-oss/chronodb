package vector

import (
	"bytes"
	"encoding/binary"
	"fmt"
	"hash/crc32"
	"io"
	"slices"

	"github.com/chronodb-oss/chronodb/internal/index/vector/hnsw"
)

// Snapshot file layout: either CHv2 (int8 HNSW) or CHvf (float32 HNSW), then temporal meta appendix.
const snapshotMagicBytes = "CHv2"
const snapshotMagicFloatBytes = "CHvf"

// ExportSnapshot writes the HNSW graph, temporal meta map, and max commit watermark
// (binary v2: header + layers + meta appendix with CRC).
func (t *TemporalVectorIndex) ExportSnapshot(w io.Writer) error {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.floatG != nil {
		if err := t.floatG.ExportSnapshot(w, t.maxCommitT); err != nil {
			return err
		}
		return writeMetaSnapshot(w, t.meta)
	}
	snap := t.graph
	if snap == nil {
		snap = hnsw.NewGraph()
	}
	if err := snap.ExportSnapshot(w, t.maxCommitT); err != nil {
		return err
	}
	return writeMetaSnapshot(w, t.meta)
}

// ImportSnapshot loads graph + meta from r and replaces this index state.
// Returns LastCommitT from the snapshot header (for delta replay ordering).
func (t *TemporalVectorIndex) ImportSnapshot(r io.Reader) (lastCommitT int64, err error) {
	var magic [4]byte
	if _, err := io.ReadFull(r, magic[:]); err != nil {
		return 0, err
	}
	rr := io.MultiReader(bytes.NewReader(magic[:]), r)
	switch string(magic[:]) {
	case snapshotMagicFloatBytes:
		fg, h, err := hnsw.ImportFloatSnapshot(rr)
		if err != nil {
			return 0, err
		}
		meta, err := readMetaSnapshot(rr)
		if err != nil {
			return 0, err
		}
		t.mu.Lock()
		defer t.mu.Unlock()
		t.graph = nil
		t.floatG = fg
		t.meta = meta
		t.maxCommitT = h.LastCommitT
		return h.LastCommitT, nil
	case snapshotMagicBytes:
		g, h, err := hnsw.ImportSnapshot(rr)
		if err != nil {
			return 0, err
		}
		meta, err := readMetaSnapshot(rr)
		if err != nil {
			return 0, err
		}
		t.mu.Lock()
		defer t.mu.Unlock()
		t.graph = g
		t.floatG = nil
		t.meta = meta
		t.maxCommitT = h.LastCommitT
		return h.LastCommitT, nil
	default:
		return 0, fmt.Errorf("vector: unknown snapshot magic %q", string(magic[:]))
	}
}

// writeMetaSnapshot appends the meta map (length-prefixed, CRC32-IEEE) using binary.BigEndian,
// matching hnsw snapshot endianness.
func writeMetaSnapshot(w io.Writer, meta map[uint64]edgeMeta) error {
	keys := make([]uint64, 0, len(meta))
	for k := range meta {
		keys = append(keys, k)
	}
	slices.Sort(keys)

	n := uint32(len(keys))
	innerLen := 4 + uint64(n)*24 // count + n × (id + validFrom + validTo)
	if innerLen > uint64(^uint32(0)) {
		return fmt.Errorf("vector: meta snapshot too large")
	}
	var lenBuf [4]byte
	binary.BigEndian.PutUint32(lenBuf[:], uint32(innerLen))
	if _, err := w.Write(lenBuf[:]); err != nil {
		return err
	}

	h := crc32.NewIEEE()
	mw := io.MultiWriter(w, h)
	if err := binary.Write(mw, binary.BigEndian, n); err != nil {
		return err
	}
	for _, id := range keys {
		m := meta[id]
		if err := binary.Write(mw, binary.BigEndian, id); err != nil {
			return err
		}
		if err := binary.Write(mw, binary.BigEndian, m.ValidFrom); err != nil {
			return err
		}
		if err := binary.Write(mw, binary.BigEndian, m.ValidTo); err != nil {
			return err
		}
	}
	var crcb [4]byte
	binary.BigEndian.PutUint32(crcb[:], h.Sum32())
	_, err := w.Write(crcb[:])
	return err
}

func readMetaSnapshot(r io.Reader) (map[uint64]edgeMeta, error) {
	var plen uint32
	if err := binary.Read(r, binary.BigEndian, &plen); err != nil {
		return nil, err
	}
	raw := make([]byte, plen)
	if _, err := io.ReadFull(r, raw); err != nil {
		return nil, err
	}
	var crc uint32
	if err := binary.Read(r, binary.BigEndian, &crc); err != nil {
		return nil, err
	}
	if crc32.ChecksumIEEE(raw) != crc {
		return nil, fmt.Errorf("vector: meta CRC mismatch")
	}
	br := bytes.NewReader(raw)
	var n uint32
	if err := binary.Read(br, binary.BigEndian, &n); err != nil {
		return nil, err
	}
	out := make(map[uint64]edgeMeta, n)
	for i := uint32(0); i < n; i++ {
		var id uint64
		var vf, vt int64
		if err := binary.Read(br, binary.BigEndian, &id); err != nil {
			return nil, err
		}
		if err := binary.Read(br, binary.BigEndian, &vf); err != nil {
			return nil, err
		}
		if err := binary.Read(br, binary.BigEndian, &vt); err != nil {
			return nil, err
		}
		out[id] = edgeMeta{ValidFrom: vf, ValidTo: vt}
	}
	return out, nil
}
