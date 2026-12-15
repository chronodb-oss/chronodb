package hnsw

// import (
// 	"encoding/binary"
// 	"errors"
// 	"fmt"
// 	"io"
// 	"slices"
// )

// const exportMagic = "CHNSW1\x00"

// Export writes base-layer nodes (key + vector) and graph hyperparameters.
// The graph is reconstructed on Import via Add (structure is re-built, not bit-identical).
//
// Deprecated: use Graph.ExportSnapshot / ImportSnapshot for O(N) topology-preserving snapshots.
// func (g *Graph) Export(w io.Writer) error {
// 	if g.Distance == nil {
// 		return errors.New("hnsw: Distance must be set before Export")
// 	}
// 	if _, err := w.Write([]byte(exportMagic)); err != nil {
// 		return err
// 	}
// 	var buf [8]byte
// 	binary.BigEndian.PutUint32(buf[0:4], uint32(g.M))
// 	binary.BigEndian.PutUint32(buf[4:8], uint32(g.EfSearch))
// 	if _, err := w.Write(buf[:]); err != nil {
// 		return err
// 	}
// 	if err := binary.Write(w, binary.BigEndian, g.Ml); err != nil {
// 		return err
// 	}
// 	distByte := byte(g.Metric)
// 	if distByte == 0 {
// 		distByte = byte(MetricCosine)
// 	}
// 	if _, err := w.Write([]byte{distByte}); err != nil {
// 		return err
// 	}

// 	if len(g.layers) == 0 {
// 		binary.BigEndian.PutUint32(buf[0:4], 0)
// 		_, err := w.Write(buf[0:4])
// 		return err
// 	}
// 	base := g.layers[0].nodes
// 	keys := make([]uint64, 0, len(base))
// 	for k := range base {
// 		keys = append(keys, k)
// 	}
// 	slices.Sort(keys)

// 	binary.BigEndian.PutUint32(buf[0:4], uint32(len(keys)))
// 	if _, err := w.Write(buf[0:4]); err != nil {
// 		return err
// 	}
// 	for _, key := range keys {
// 		node := base[key]
// 		binary.BigEndian.PutUint64(buf[0:8], key)
// 		if _, err := w.Write(buf[0:8]); err != nil {
// 			return err
// 		}
// 		dim := uint32(len(node.Value))
// 		binary.BigEndian.PutUint32(buf[0:4], dim)
// 		if _, err := w.Write(buf[0:4]); err != nil {
// 			return err
// 		}
// 		for _, b := range node.Value {
// 			if _, err := w.Write([]byte{byte(b)}); err != nil {
// 				return err
// 			}
// 		}
// 	}
// 	return nil
// }

// Import reads an Export stream and builds a new graph via Add.
// func Import(r io.Reader) (*Graph, error) {
// 	magic := make([]byte, len(exportMagic))
// 	if _, err := io.ReadFull(r, magic); err != nil {
// 		return nil, err
// 	}
// 	if string(magic) != exportMagic {
// 		return nil, fmt.Errorf("hnsw: bad export magic")
// 	}
// 	var hdr [8]byte
// 	if _, err := io.ReadFull(r, hdr[:]); err != nil {
// 		return nil, err
// 	}
// 	M := int(binary.BigEndian.Uint32(hdr[0:4]))
// 	ef := int(binary.BigEndian.Uint32(hdr[4:8]))
// 	var ml float64
// 	if err := binary.Read(r, binary.BigEndian, &ml); err != nil {
// 		return nil, err
// 	}
// 	var distB [1]byte
// 	if _, err := io.ReadFull(r, distB[:]); err != nil {
// 		return nil, err
// 	}
// 	var dist DistanceFunc
// 	var metric DistanceMetric
// 	switch distB[0] {
// 	case byte(MetricL2):
// 		dist = EuclideanDistance
// 		metric = MetricL2
// 	default:
// 		dist = CosineDistance
// 		metric = MetricCosine
// 	}
// 	var nbuf [4]byte
// 	if _, err := io.ReadFull(r, nbuf[:]); err != nil {
// 		return nil, err
// 	}
// 	n := int(binary.BigEndian.Uint32(nbuf[:]))
// 	g := NewGraph()
// 	g.M = M
// 	g.EfSearch = ef
// 	g.Ml = ml
// 	g.Distance = dist
// 	g.Metric = metric

// 	for i := 0; i < n; i++ {
// 		var kbuf [8]byte
// 		if _, err := io.ReadFull(r, kbuf[:]); err != nil {
// 			return nil, err
// 		}
// 		key := binary.BigEndian.Uint64(kbuf[:])
// 		if _, err := io.ReadFull(r, nbuf[:]); err != nil {
// 			return nil, err
// 		}
// 		dim := int(binary.BigEndian.Uint32(nbuf[:]))
// 		vec := make([]int8, dim)
// 		for j := range vec {
// 			var b [1]byte
// 			if _, err := io.ReadFull(r, b[:]); err != nil {
// 				return nil, err
// 			}
// 			vec[j] = int8(b[0])
// 		}
// 		g.Add(MakeNode(key, vec))
// 	}
// 	return g, nil
// }
