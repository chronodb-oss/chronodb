package hnsw

import "io"

// PersistentHNSW is the binary snapshot surface for the in-memory HNSW graph.
// Delta catch-up from the LSM store is orchestrated by engine.Open using the
// LastCommitT field in SnapshotHeader plus badger.Store.StreamEdgesAfterCommit,
// not inside ImportSnapshot.
type PersistentHNSW interface {
	ExportSnapshot(w io.Writer, lastCommitT int64) error
}

var _ PersistentHNSW = (*Graph)(nil)
