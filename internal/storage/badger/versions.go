package badger

import (
	"encoding/binary"
	"errors"
	"fmt"
	"slices"

	"github.com/chronodb-oss/chronodb/internal/core"
	bg "github.com/dgraph-io/badger/v4"
)

// Versioned storage.
//
// e:<id> always holds the version the database currently believes. When a write replaces or
// retracts it, the outgoing version moves to v:<id><commitT>, so every past belief stays
// readable. The version believed at transaction time S is the one with the greatest commit
// time <= S.
//
//	v:<EdgeID 8B><CommitT 8B> -> <kind 1B><edge>
//
// Most versions differ from their successor only in their validity window, because a close
// rewrites nothing else. Those rows are stored without vector and payload (versionCompact)
// and borrow both from the next newer version.
//
// G: and R: mirror g: and r: for edges whose current version no longer has that adjacency
// (endpoints changed, or the edge was retracted). As-of traversals read both families.

const (
	versionFull      byte = 1 // complete edge
	versionCompact   byte = 2 // vector and payload equal those of the next newer version
	versionRetracted byte = 3 // the edge was withdrawn at this commit; no body
)

var (
	// ErrCommitOrder is returned when a write carries an older commit time than the stored row.
	ErrCommitOrder = errors.New("badger: commit time precedes the stored version")
	// ErrBatchTooLarge is returned when an all-or-nothing write cannot fit in one transaction.
	ErrBatchTooLarge = errors.New("badger: atomic write exceeds the transaction limit")
)

// VersionRow is one raw v: row. Edge is nil for retractions and has no vector when Compact.
type VersionRow struct {
	CommitT   int64
	Retracted bool
	Compact   bool
	Edge      *core.Edge
}

// Version is one resolved version of an edge.
type Version struct {
	Edge *core.Edge
	// SupersededT is the commit time at which the database stopped believing this version,
	// or 0 while it is current.
	SupersededT int64
}

// edgeOps bounds the Badger operations one edge write can issue: five current keys, up to
// seven deletes for the outgoing version, and three history keys.
const edgeOps = 15

// PutEdges writes edges in order and returns the version each one replaced (nil when new).
//
// All keys of one edge commit together. The whole call is atomic when it fits in a single
// Badger transaction; larger calls commit in several, so a crash can persist a prefix. On
// error, the returned slice covers exactly the edges that are durable.
func (s *Store) PutEdges(edges []*core.Edge) ([]*core.Edge, error) {
	return s.putEdges(edges, false)
}

// PutEdgesAtomic is PutEdges, except that nothing is written unless everything is.
func (s *Store) PutEdgesAtomic(edges []*core.Edge) ([]*core.Edge, error) {
	return s.putEdges(edges, true)
}

func (s *Store) putEdges(edges []*core.Edge, atomic bool) ([]*core.Edge, error) {
	if len(edges) == 0 {
		return nil, nil
	}
	maxOps, maxBytes := s.db.MaxBatchCount(), s.db.MaxBatchSize()
	prevs := make([]*core.Edge, 0, len(edges))
	durable := 0
	txn := s.db.NewTransaction(true)
	defer func() { txn.Discard() }()
	var ops, size int64

	commit := func() error {
		if err := txn.Commit(); err != nil {
			return err
		}
		durable = len(prevs)
		return nil
	}

	for _, e := range edges {
		data, err := core.Marshal(e)
		if err != nil {
			return prevs[:durable], fmt.Errorf("marshal edge: %w", err)
		}
		prev, prevSize, err := getEdgeInTxn(txn, e.ID)
		if err != nil {
			return prevs[:durable], err
		}
		// old is the version that becomes history. An equal commit time means this write
		// repeats an ID: nobody could have seen the first copy, so history resumes from the
		// version before it, whose stored row may have borrowed the first copy's body.
		old := prev
		if prev != nil && prev.CommitT == e.CommitT {
			old, err = EdgeAsOfInTxn(txn, e.ID, e.CommitT-1)
			if err != nil && !errors.Is(err, ErrEdgeNotFound) {
				return prevs[:durable], err
			}
			if old != nil {
				prevSize += core.MarshalSize(old)
			}
		}
		// Index keys and values are under 96 bytes each including Badger's own overhead.
		need := int64(len(data)+prevSize) + edgeOps*96
		if ops > 0 && (ops+edgeOps >= maxOps || size+need >= maxBytes) {
			if atomic {
				return nil, ErrBatchTooLarge
			}
			if err := commit(); err != nil {
				return prevs[:durable], err
			}
			txn = s.db.NewTransaction(true)
			ops, size = 0, 0
		}
		if err := putEdgeInTxn(txn, e, prev, old, data); err != nil {
			if errors.Is(err, bg.ErrTxnTooBig) {
				err = fmt.Errorf("%w: edge %d", ErrBatchTooLarge, e.ID)
			}
			return prevs[:durable], err
		}
		ops += edgeOps
		size += need
		prevs = append(prevs, prev)
	}
	if err := commit(); err != nil {
		return prevs[:durable], err
	}
	return prevs, nil
}

// PutEdge atomically writes one edge with all its index keys, keeping the version it
// replaces. Graph index values carry ValidFrom/ValidTo so iterators can filter by valid time
// without loading the edge.
func (s *Store) PutEdge(e *core.Edge) error {
	_, err := s.PutEdges([]*core.Edge{e})
	return err
}

func getEdgeInTxn(txn *bg.Txn, id uint64) (*core.Edge, int, error) {
	item, err := txn.Get(EncodeEdgeKey(id))
	if err != nil {
		if errors.Is(err, bg.ErrKeyNotFound) {
			return nil, 0, nil
		}
		return nil, 0, err
	}
	var edge *core.Edge
	var size int
	err = item.Value(func(val []byte) error {
		size = len(val)
		edge, err = core.Unmarshal(val)
		return err
	})
	return edge, size, err
}

// putEdgeInTxn stores e over prev and archives old, which is prev unless e repeats its commit.
func putEdgeInTxn(txn *bg.Txn, e, prev, old *core.Edge, data []byte) error {
	if prev != nil {
		if e.CommitT < prev.CommitT {
			return fmt.Errorf("%w: edge %d has %d, got %d", ErrCommitOrder, e.ID, prev.CommitT, e.CommitT)
		}
		if err := deleteSecondaryKeys(txn, prev); err != nil {
			return err
		}
		if err := deleteLegacyGraphIfOwned(txn, prev); err != nil {
			return err
		}
	}
	if old != nil {
		compact := slices.Equal(old.Vector, e.Vector) &&
			slices.Equal(old.VectorFloat, e.VectorFloat) &&
			slices.Equal(old.Payload, e.Payload)
		if err := putVersion(txn, old, compact); err != nil {
			return err
		}
		if !sameAdjacency(old, e) {
			if err := putPastAdjacency(txn, old); err != nil {
				return err
			}
		}
	}
	if err := txn.Set(EncodeEdgeKey(e.ID), data); err != nil {
		return err
	}
	graphVal := EncodeGraphValue(e.ID, e.ValidFrom, e.ValidTo)
	if err := txn.Set(EncodeGraphKey(e.Source, e.Relation, e.Target, e.ID), graphVal); err != nil {
		return err
	}
	if err := txn.Set(EncodeReverseGraphKey(e.Target, e.Relation, e.Source, e.ID), graphVal); err != nil {
		return err
	}
	if err := txn.Set(EncodeTemporalKey(e.ValidFrom, e.ID), nil); err != nil {
		return err
	}
	return txn.Set(EncodeCommitKey(e.CommitT, e.ID), nil)
}

func sameAdjacency(a, b *core.Edge) bool {
	return a.Source == b.Source && a.Target == b.Target && a.Relation == b.Relation
}

func putVersion(txn *bg.Txn, e *core.Edge, compact bool) error {
	kind, row := versionFull, *e
	if compact {
		kind = versionCompact
		row.Vector, row.VectorFloat, row.Payload = nil, nil, nil
	}
	body, err := core.Marshal(&row)
	if err != nil {
		return fmt.Errorf("marshal version: %w", err)
	}
	return txn.Set(EncodeVersionKey(e.ID, e.CommitT), append([]byte{kind}, body...))
}

func putPastAdjacency(txn *bg.Txn, e *core.Edge) error {
	if err := txn.Set(encodeAdjacency(PrefixPastGraph, e.Source, e.Relation, e.Target, e.ID), nil); err != nil {
		return err
	}
	return txn.Set(encodeAdjacency(PrefixPastReverseGraph, e.Target, e.Relation, e.Source, e.ID), nil)
}

// RetractEdge withdraws an edge as of commitT. Current reads no longer see it; reads as of an
// earlier commit time still do. Returns the withdrawn version, or ErrEdgeNotFound.
func (s *Store) RetractEdge(id uint64, commitT int64) (*core.Edge, error) {
	var prev *core.Edge
	err := s.db.Update(func(txn *bg.Txn) error {
		var err error
		if prev, _, err = getEdgeInTxn(txn, id); err != nil {
			return err
		}
		if prev == nil {
			return ErrEdgeNotFound
		}
		if commitT <= prev.CommitT {
			return fmt.Errorf("%w: edge %d has %d, got %d", ErrCommitOrder, id, prev.CommitT, commitT)
		}
		if err := putVersion(txn, prev, false); err != nil {
			return err
		}
		if err := putPastAdjacency(txn, prev); err != nil {
			return err
		}
		if err := txn.Set(EncodeVersionKey(id, commitT), []byte{versionRetracted}); err != nil {
			return err
		}
		if err := txn.Delete(EncodeEdgeKey(id)); err != nil {
			return err
		}
		if err := deleteSecondaryKeys(txn, prev); err != nil {
			return err
		}
		return deleteLegacyGraphIfOwned(txn, prev)
	})
	if err != nil {
		return nil, err
	}
	return prev, nil
}

// DeleteEdge erases an edge and its entire history. Returns the current version (nil if the
// edge had already been retracted) and whether anything was stored under id.
//
// An edge with a very long history is erased in several transactions, oldest versions first.
// If that is interrupted, the edge is still there and deleting it again finishes the job.
func (s *Store) DeleteEdge(id uint64) (*core.Edge, bool, error) {
	const chunk = 4096 // versions; each needs at most three deletes
	found := false
	for {
		var cur *core.Edge
		last := false
		err := s.db.Update(func(txn *bg.Txn) error {
			rows, err := versionRows(txn, id, chunk)
			if err != nil {
				return err
			}
			found = found || len(rows) > 0
			for _, r := range rows {
				if err := deleteVersion(txn, id, r); err != nil {
					return err
				}
			}
			if last = len(rows) < chunk; !last {
				return nil
			}
			if cur, _, err = getEdgeInTxn(txn, id); err != nil || cur == nil {
				return err
			}
			found = true
			if err := txn.Delete(EncodeEdgeKey(id)); err != nil {
				return err
			}
			if err := deleteSecondaryKeys(txn, cur); err != nil {
				return err
			}
			return deleteLegacyGraphIfOwned(txn, cur)
		})
		if err != nil {
			return nil, false, err
		}
		if last {
			return cur, found, nil
		}
	}
}

func deleteVersion(txn *bg.Txn, id uint64, r VersionRow) error {
	if err := txn.Delete(EncodeVersionKey(id, r.CommitT)); err != nil || r.Edge == nil {
		return err
	}
	if err := txn.Delete(encodeAdjacency(PrefixPastGraph, r.Edge.Source, r.Edge.Relation, r.Edge.Target, id)); err != nil {
		return err
	}
	return txn.Delete(encodeAdjacency(PrefixPastReverseGraph, r.Edge.Target, r.Edge.Relation, r.Edge.Source, id))
}

func decodeVersion(key, val []byte, withPayload bool) (VersionRow, error) {
	_, commitT := DecodeVersionKey(key)
	row := VersionRow{CommitT: commitT}
	if len(val) == 0 {
		return row, fmt.Errorf("%w: empty version row", core.ErrCorruptData)
	}
	switch val[0] {
	case versionRetracted:
		row.Retracted = true
		return row, nil
	case versionCompact:
		row.Compact = true
	case versionFull:
	default:
		return row, fmt.Errorf("%w: version kind %d", core.ErrCorruptData, val[0])
	}
	decode := core.Unmarshal
	if !withPayload {
		decode = core.UnmarshalIndexed
	}
	var err error
	row.Edge, err = decode(val[1:])
	return row, err
}

// versionRows returns up to limit stored past versions of id, oldest first, without payloads.
func versionRows(txn *bg.Txn, id uint64, limit int) ([]VersionRow, error) {
	var rows []VersionRow
	prefix := versionPrefix(id)
	opts := bg.DefaultIteratorOptions
	opts.Prefix = prefix
	opts.PrefetchValues = false
	it := txn.NewIterator(opts)
	defer it.Close()
	for it.Seek(prefix); it.ValidForPrefix(prefix) && len(rows) < limit; it.Next() {
		item := it.Item()
		if err := item.Value(func(v []byte) error {
			r, err := decodeVersion(item.Key(), v, false)
			rows = append(rows, r)
			return err
		}); err != nil {
			return nil, err
		}
	}
	return rows, nil
}

// walkVersions calls fn for each complete version of id, newest first, until fn returns false.
// A retraction is reported as a Version with a nil Edge. since is when a version took effect.
func walkVersions(txn *bg.Txn, id uint64, fn func(v Version, since int64) bool) error {
	newer, _, err := getEdgeInTxn(txn, id)
	if err != nil {
		return err
	}
	var until int64
	if newer != nil {
		if !fn(Version{Edge: newer}, newer.CommitT) {
			return nil
		}
		until = newer.CommitT
	}
	prefix := versionPrefix(id)
	opts := bg.DefaultIteratorOptions
	opts.Prefix = prefix
	opts.Reverse = true
	opts.PrefetchValues = false // usually one row is read; prefetching starts goroutines
	it := txn.NewIterator(opts)
	defer it.Close()
	for it.Seek(EncodeVersionKey(id, -1)); it.ValidForPrefix(prefix); it.Next() {
		item := it.Item()
		var r VersionRow
		if err := item.Value(func(v []byte) error {
			r, err = decodeVersion(item.Key(), v, true)
			return err
		}); err != nil {
			return fmt.Errorf("edge %d: %w", id, err)
		}
		if r.Compact {
			if newer == nil {
				return fmt.Errorf("%w: edge %d version %d has no body", core.ErrCorruptData, id, r.CommitT)
			}
			r.Edge.Vector, r.Edge.VectorFloat, r.Edge.Payload = newer.Vector, newer.VectorFloat, newer.Payload
		}
		if !fn(Version{Edge: r.Edge, SupersededT: until}, r.CommitT) {
			return nil
		}
		newer, until = r.Edge, r.CommitT
	}
	return nil
}

// History returns every version of an edge the database has believed, oldest first.
func (s *Store) History(id uint64) ([]Version, error) {
	var out []Version
	err := s.db.View(func(txn *bg.Txn) error {
		return walkVersions(txn, id, func(v Version, _ int64) bool {
			if v.Edge != nil {
				out = append(out, v)
			}
			return true
		})
	})
	if err != nil {
		return nil, err
	}
	if len(out) == 0 {
		return nil, ErrEdgeNotFound
	}
	slices.Reverse(out)
	return out, nil
}

// EdgeInTxn returns the current version of an edge, or ErrEdgeNotFound.
func EdgeInTxn(txn *bg.Txn, id uint64) (*core.Edge, error) {
	e, _, err := getEdgeInTxn(txn, id)
	if err == nil && e == nil {
		err = ErrEdgeNotFound
	}
	return e, err
}

// EdgeAsOfInTxn returns the version of an edge the database believed at transaction time asOf
// (Unix nanoseconds), or ErrEdgeNotFound.
func EdgeAsOfInTxn(txn *bg.Txn, id uint64, asOf int64) (*core.Edge, error) {
	var out *core.Edge
	err := walkVersions(txn, id, func(v Version, since int64) bool {
		if since > asOf {
			return true
		}
		out = v.Edge
		return false
	})
	if err == nil && out == nil {
		err = ErrEdgeNotFound
	}
	return out, err
}

// GetEdgeAsOf is EdgeAsOfInTxn in a transaction of its own.
func (s *Store) GetEdgeAsOf(id uint64, asOf int64) (*core.Edge, error) {
	var out *core.Edge
	err := s.db.View(func(txn *bg.Txn) error {
		var err error
		out, err = EdgeAsOfInTxn(txn, id, asOf)
		return err
	})
	return out, err
}

// StreamEdgesAsOf calls fn, in ID order, with every edge the database believed at transaction
// time asOf (Unix nanoseconds), as it was then.
func (s *Store) StreamEdgesAsOf(asOf int64, fn func(*core.Edge) error) error {
	return s.db.View(func(txn *bg.Txn) error {
		// A retracted edge has only v: rows, an unchanged one only an e: row: merge both.
		current := newIDCursor(txn, PrefixEdge)
		defer current.it.Close()
		past := newIDCursor(txn, PrefixVersion)
		defer past.it.Close()
		for current.ok || past.ok {
			id := current.id
			if !current.ok || (past.ok && past.id < id) {
				id = past.id
			}
			e, err := EdgeAsOfInTxn(txn, id, asOf)
			if err == nil {
				err = fn(e)
			} else if errors.Is(err, ErrEdgeNotFound) {
				err = nil
			}
			if err != nil {
				return err
			}
			current.skip(id)
			past.skip(id)
		}
		return nil
	})
}

// idCursor walks the distinct edge IDs of a key family laid out as <prefix 2B><EdgeID 8B>...
type idCursor struct {
	it     *bg.Iterator
	prefix []byte
	id     uint64
	ok     bool
}

func newIDCursor(txn *bg.Txn, prefix []byte) *idCursor {
	opts := bg.DefaultIteratorOptions
	opts.Prefix = prefix
	opts.PrefetchValues = false
	c := &idCursor{it: txn.NewIterator(opts), prefix: prefix}
	c.it.Seek(prefix)
	c.load()
	return c
}

func (c *idCursor) load() {
	if c.ok = c.it.ValidForPrefix(c.prefix); c.ok {
		c.id = binary.BigEndian.Uint64(c.it.Item().Key()[2:])
	}
}

// skip moves past every key of id, if the cursor is on it.
func (c *idCursor) skip(id uint64) {
	for c.ok && c.id == id {
		c.it.Next()
		c.load()
	}
}

// ScanCurrent streams every current edge in ID order without its payload.
func (s *Store) ScanCurrent(fn func(*core.Edge) error) error {
	return s.StreamKeys(PrefixEdge, func(_, v []byte) error {
		e, err := core.UnmarshalIndexed(v)
		if err != nil {
			return err
		}
		return fn(e)
	})
}

// ScanVersions streams past versions grouped by edge ID, oldest first, without payloads.
func (s *Store) ScanVersions(fn func(id uint64, rows []VersionRow) error) error {
	var cur uint64
	var rows []VersionRow
	err := s.StreamKeys(PrefixVersion, func(k, v []byte) error {
		id, _ := DecodeVersionKey(k)
		if id != cur && len(rows) > 0 {
			if err := fn(cur, rows); err != nil {
				return err
			}
			rows = nil
		}
		cur = id
		r, err := decodeVersion(k, v, false)
		if err != nil {
			return fmt.Errorf("edge %d: %w", id, err)
		}
		rows = append(rows, r)
		return nil
	})
	if err != nil || len(rows) == 0 {
		return err
	}
	return fn(cur, rows)
}

// DropLegacyBitmaps removes persisted tag bitmaps. They are now derived from edge rows on
// open, so a stored copy could only disagree with them. Returns the number removed.
func (s *Store) DropLegacyBitmaps() (int, error) {
	var keys [][]byte
	err := s.StreamKeys(PrefixBitmap, func(k, _ []byte) error {
		keys = append(keys, slices.Clone(k))
		return nil
	})
	if err != nil || len(keys) == 0 {
		return 0, err
	}
	wb := s.db.NewWriteBatch()
	defer wb.Cancel()
	for _, k := range keys {
		if err := wb.Delete(k); err != nil {
			return 0, err
		}
	}
	return len(keys), wb.Flush()
}

func versionPrefix(id uint64) []byte { return EncodeVersionKey(id, 0)[:10] }

// EncodeVersionKey returns v:<EdgeID 8B><CommitT 8B>.
func EncodeVersionKey(id uint64, commitT int64) []byte {
	buf := make([]byte, 2+8+8)
	copy(buf, PrefixVersion)
	binary.BigEndian.PutUint64(buf[2:], id)
	binary.BigEndian.PutUint64(buf[10:], uint64(commitT))
	return buf
}

// DecodeVersionKey extracts the edge ID and commit time from a v: key.
func DecodeVersionKey(key []byte) (id uint64, commitT int64) {
	return binary.BigEndian.Uint64(key[2:]), int64(binary.BigEndian.Uint64(key[10:]))
}
