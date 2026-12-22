package badger

import "encoding/binary"

// Key prefixes for the five index families.
// Single-byte prefixes keep keys compact and enable fast prefix iteration.
var (
	PrefixEdge         = []byte("e:")
	PrefixGraph        = []byte("g:")
	PrefixReverseGraph = []byte("r:")
	PrefixTemporal     = []byte("t:")
	PrefixCommit       = []byte("c:")
	// Transaction-time history (see versions.go)
	PrefixVersion          = []byte("v:") // v:<EdgeID 8B><CommitT 8B> -> superseded version
	PrefixPastGraph        = []byte("G:") // g: layout, for adjacency the current version lost
	PrefixPastReverseGraph = []byte("R:") // r: layout, likewise
	// Attribute / tag index (Step 2)
	PrefixRegistryTag = []byte("a:") // a:<tagID 4B> -> "key:value" string
	PrefixKeyName     = []byte("k:") // k:<keyID 4B> -> attribute key name
	PrefixRelation    = []byte("n:") // n:<relation 2B> -> relation name
	PrefixMeta        = []byte("m:") // m:<name> -> database-wide setting
	PrefixBitmap      = []byte("b:") // legacy persisted tag bitmaps; dropped on open
)

// EncodeEdgeKey returns the primary key: e:<EdgeID 8B>
func EncodeEdgeKey(id uint64) []byte {
	buf := make([]byte, 2+8)
	copy(buf, PrefixEdge)
	binary.BigEndian.PutUint64(buf[2:], id)
	return buf
}

// DecodeEdgeKey extracts the edge ID from an e: key.
func DecodeEdgeKey(key []byte) uint64 {
	return binary.BigEndian.Uint64(key[2:])
}

// EncodeGraphKeyLegacy returns the pre-edge-ID forward adjacency key (20 bytes):
// g:<Source 8B><Relation 2B><Target 8B>.
func EncodeGraphKeyLegacy(source uint64, relation uint16, target uint64) []byte {
	buf := make([]byte, 2+8+2+8)
	copy(buf, PrefixGraph)
	binary.BigEndian.PutUint64(buf[2:], source)
	binary.BigEndian.PutUint16(buf[10:], relation)
	binary.BigEndian.PutUint64(buf[12:], target)
	return buf
}

// EncodeGraphKey returns the forward adjacency key:
// g:<Source 8B><Relation 2B><Target 8B><EdgeID 8B>.
func EncodeGraphKey(source uint64, relation uint16, target uint64, edgeID uint64) []byte {
	return encodeAdjacency(PrefixGraph, source, relation, target, edgeID)
}

// encodeAdjacency returns <prefix 2B><near 8B><Relation 2B><far 8B><EdgeID 8B>.
func encodeAdjacency(prefix []byte, near uint64, relation uint16, far uint64, edgeID uint64) []byte {
	buf := make([]byte, 2+8+2+8+8)
	copy(buf, prefix)
	binary.BigEndian.PutUint64(buf[2:], near)
	binary.BigEndian.PutUint16(buf[10:], relation)
	binary.BigEndian.PutUint64(buf[12:], far)
	binary.BigEndian.PutUint64(buf[20:], edgeID)
	return buf
}

// DecodeGraphKey extracts source, relation, target from a g: key.
func DecodeGraphKey(key []byte) (source uint64, relation uint16, target uint64) {
	source = binary.BigEndian.Uint64(key[2:])
	relation = binary.BigEndian.Uint16(key[10:])
	target = binary.BigEndian.Uint64(key[12:])
	return
}

// DecodeGraphEdgeID extracts EdgeID from a g: key.
func DecodeGraphEdgeID(key []byte) uint64 {
	if len(key) < 28 {
		return 0
	}
	return binary.BigEndian.Uint64(key[20:])
}

// EncodeReverseGraphKeyLegacy returns the pre-edge-ID reverse adjacency key (20 bytes).
func EncodeReverseGraphKeyLegacy(target uint64, relation uint16, source uint64) []byte {
	buf := make([]byte, 2+8+2+8)
	copy(buf, PrefixReverseGraph)
	binary.BigEndian.PutUint64(buf[2:], target)
	binary.BigEndian.PutUint16(buf[10:], relation)
	binary.BigEndian.PutUint64(buf[12:], source)
	return buf
}

// EncodeReverseGraphKey returns the reverse adjacency key:
// r:<Target 8B><Relation 2B><Source 8B><EdgeID 8B>.
func EncodeReverseGraphKey(target uint64, relation uint16, source uint64, edgeID uint64) []byte {
	return encodeAdjacency(PrefixReverseGraph, target, relation, source, edgeID)
}

// DecodeReverseGraphKey extracts target, relation, source from an r: key.
func DecodeReverseGraphKey(key []byte) (target uint64, relation uint16, source uint64) {
	target = binary.BigEndian.Uint64(key[2:])
	relation = binary.BigEndian.Uint16(key[10:])
	source = binary.BigEndian.Uint64(key[12:])
	return
}

// DecodeReverseGraphEdgeID extracts EdgeID from an r: key.
func DecodeReverseGraphEdgeID(key []byte) uint64 {
	if len(key) < 28 {
		return 0
	}
	return binary.BigEndian.Uint64(key[20:])
}

// EncodeTemporalKey returns the temporal start key: t:<ValidFrom 8B><EdgeID 8B>
func EncodeTemporalKey(validFrom int64, id uint64) []byte {
	buf := make([]byte, 2+8+8)
	copy(buf, PrefixTemporal)
	binary.BigEndian.PutUint64(buf[2:], uint64(validFrom))
	binary.BigEndian.PutUint64(buf[10:], id)
	return buf
}

// DecodeTemporalKey extracts validFrom and edge ID from a t: key.
func DecodeTemporalKey(key []byte) (validFrom int64, id uint64) {
	validFrom = int64(binary.BigEndian.Uint64(key[2:]))
	id = binary.BigEndian.Uint64(key[10:])
	return
}

// EncodeCommitKey returns the commit-time key: c:<CommitT 8B><EdgeID 8B>
func EncodeCommitKey(commitT int64, id uint64) []byte {
	buf := make([]byte, 2+8+8)
	copy(buf, PrefixCommit)
	binary.BigEndian.PutUint64(buf[2:], uint64(commitT))
	binary.BigEndian.PutUint64(buf[10:], id)
	return buf
}

// DecodeCommitKey extracts commitT and edge ID from a c: key.
func DecodeCommitKey(key []byte) (commitT int64, id uint64) {
	commitT = int64(binary.BigEndian.Uint64(key[2:]))
	id = binary.BigEndian.Uint64(key[10:])
	return
}

// GraphPrefixForSource returns the prefix to iterate all outgoing edges of a source node.
func GraphPrefixForSource(source uint64) []byte { return AdjacencyPrefix(PrefixGraph, source) }

// ReverseGraphPrefixForTarget returns the prefix to iterate all incoming edges of a target node.
func ReverseGraphPrefixForTarget(target uint64) []byte {
	return AdjacencyPrefix(PrefixReverseGraph, target)
}

// AdjacencyPrefix returns the prefix of node's entries in the g:, r:, G: or R: family.
func AdjacencyPrefix(family []byte, node uint64) []byte {
	buf := make([]byte, 2+8)
	copy(buf, family)
	binary.BigEndian.PutUint64(buf[2:], node)
	return buf
}

// EncodeRegistryTagKey returns a:<tagID 4B> for the tag registry (compound key:value -> tagID).
func EncodeRegistryTagKey(tagID uint32) []byte {
	buf := make([]byte, 2+4)
	copy(buf, PrefixRegistryTag)
	binary.BigEndian.PutUint32(buf[2:], tagID)
	return buf
}

// DecodeRegistryTagKey extracts tagID from an a: key.
func DecodeRegistryTagKey(key []byte) uint32 {
	return binary.BigEndian.Uint32(key[2:])
}

// EncodeKeyNameKey returns k:<keyID 4B> for the attribute key name registry.
func EncodeKeyNameKey(keyID uint32) []byte {
	buf := make([]byte, 2+4)
	copy(buf, PrefixKeyName)
	binary.BigEndian.PutUint32(buf[2:], keyID)
	return buf
}

// DecodeKeyNameKey extracts keyID from a k: key.
func DecodeKeyNameKey(key []byte) uint32 {
	return binary.BigEndian.Uint32(key[2:])
}

// EncodeRelationKey returns n:<relation 2B> for the relation dictionary.
func EncodeRelationKey(id uint16) []byte {
	return binary.BigEndian.AppendUint16([]byte("n:"), id)
}

// DecodeRelationKey extracts the relation ID from an n: key.
func DecodeRelationKey(key []byte) uint16 { return binary.BigEndian.Uint16(key[2:]) }

// EncodeBitmapKey returns b:<tagID 4B> for a Roaring Bitmap of edge IDs.
func EncodeBitmapKey(tagID uint32) []byte {
	buf := make([]byte, 2+4)
	copy(buf, PrefixBitmap)
	binary.BigEndian.PutUint32(buf[2:], tagID)
	return buf
}

// DecodeBitmapKey extracts tagID from a b: key.
func DecodeBitmapKey(key []byte) uint32 {
	return binary.BigEndian.Uint32(key[2:])
}

// GraphValueSize is the byte length of the enriched graph index value:
// [EdgeID:8][ValidFrom:8][ValidTo:8].
// Storing temporal bounds alongside the EdgeID lets iterators perform temporal
// filtering without touching the full Edge blob.
const GraphValueSize = 24

// EncodeGraphValue packs EdgeID + bitemporal bounds into a 24-byte value.
func EncodeGraphValue(edgeID uint64, validFrom, validTo int64) []byte {
	buf := make([]byte, GraphValueSize)
	binary.BigEndian.PutUint64(buf[0:], edgeID)
	binary.BigEndian.PutUint64(buf[8:], uint64(validFrom))
	binary.BigEndian.PutUint64(buf[16:], uint64(validTo))
	return buf
}

// DecodeGraphValue unpacks EdgeID + bitemporal bounds from an enriched graph value.
// Values shorter than GraphValueSize return zeros for the missing fields.
func DecodeGraphValue(val []byte) (edgeID uint64, validFrom, validTo int64) {
	if len(val) >= 8 {
		edgeID = binary.BigEndian.Uint64(val[0:])
	}
	if len(val) >= 16 {
		validFrom = int64(binary.BigEndian.Uint64(val[8:]))
	}
	if len(val) >= GraphValueSize {
		validTo = int64(binary.BigEndian.Uint64(val[16:]))
	}
	return
}
