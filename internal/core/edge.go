package core

import (
	"math"
	"time"
)

// CurrentValidTo marks an edge version that has not been superseded (open-ended validity).
const CurrentValidTo = math.MaxInt64

// Time conventions (canonical across storage, indexes, and the gRPC API):
//
//   - Valid time (ValidFrom, ValidTo, and every validAt query argument) is Unix seconds.
//   - Transaction time (CommitT) is Unix nanoseconds.
//   - Validity is the half-open interval [ValidFrom, ValidTo): an edge closed at T and its
//     successor opened at T never overlap.

// Edge is the Versioned Vector Edge (VVE) — the atomic storage primitive
// that fuses semantic meaning, structural relationships, and bitemporal validity.
type Edge struct {
	ID       uint64 // Monotonic ID
	Source   uint64 // From Node ID
	Target   uint64 // To Node ID
	Relation uint16 // Internalized relation string dictionary

	Vector []int8 // SQ8 Quantized Embedding

	// VectorFloat is optional raw float32 embedding (mutually exclusive with Vector for indexing).
	// Used for benchmarks / opt-in float HNSW; persisted after the payload section in Marshal.
	VectorFloat []float32

	CommitT   int64 // Transaction time, Unix nanoseconds
	ValidFrom int64 // Valid-time start (inclusive), Unix seconds
	ValidTo   int64 // Valid-time end (exclusive), Unix seconds; CurrentValidTo if current

	// AttrIDs are internalized tag IDs (key:value pairs) for indexed filtering.
	AttrIDs []uint32
	Payload []byte // Opaque blob (JSON/Protobuf) for non-indexed metadata
}

// IsCurrent returns true if this edge version has not been superseded.
func (e *Edge) IsCurrent() bool {
	return e.ValidTo == CurrentValidTo
}

// IsValidAt reports whether this edge version is valid at t (Unix seconds).
func (e *Edge) IsValidAt(t int64) bool {
	return ValidAt(e.ValidFrom, e.ValidTo, t)
}

// ValidAt reports whether t lies in the half-open validity interval [validFrom, validTo).
func ValidAt(validFrom, validTo, t int64) bool {
	return validFrom <= t && t < validTo
}

// NowValidTime returns the current time in valid-time units (Unix seconds).
func NowValidTime() int64 {
	return time.Now().Unix()
}

// NowCommitTime returns the current time in transaction-time units (Unix nanoseconds).
func NowCommitTime() int64 {
	return time.Now().UnixNano()
}
