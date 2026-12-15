package attribute

import (
	"bytes"
	"errors"
	"fmt"
	"log"
	"math"
	"sync"
	"time"

	"github.com/RoaringBitmap/roaring"
	"github.com/chronodb-oss/chronodb/internal/core"
	"github.com/chronodb-oss/chronodb/internal/storage/badger"
	bg "github.com/dgraph-io/badger/v4"
)

const defaultMergeInterval = 1 * time.Second

// BitmapIndex stores inverted Roaring Bitmaps per tag ID (b: prefix).
// Edge IDs must fit in uint32 for Roaring membership (Phase 1 constraint).
//
// Writes use Badger's MergeOperator to avoid the read-modify-write bottleneck:
// each AddEdge sends a tiny single-element bitmap delta; Badger unions them in
// the background during compaction. Only RemoveEdge (rare in an append-only
// temporal DB) falls back to a load-modify-save path.
type BitmapIndex struct {
	registry *Registry
	store    *badger.Store

	mu  sync.Mutex
	ops map[uint32]*bg.MergeOperator
}

// NewBitmapIndex constructs a bitmap index using the given registry and store.
func NewBitmapIndex(reg *Registry, store *badger.Store) *BitmapIndex {
	return &BitmapIndex{
		registry: reg,
		store:    store,
		ops:      make(map[uint32]*bg.MergeOperator),
	}
}

// Close flushes and stops all active merge operators. Must be called before
// closing the underlying Badger store.
func (b *BitmapIndex) Close() {
	b.mu.Lock()
	defer b.mu.Unlock()
	for _, op := range b.ops {
		op.Stop()
	}
	b.ops = make(map[uint32]*bg.MergeOperator)
}

// Registry returns the associated tag registry.
func (b *BitmapIndex) Registry() *Registry { return b.registry }

func edgeID32(id uint64) (uint32, error) {
	if id > math.MaxUint32 {
		return 0, fmt.Errorf("attribute: edge ID %d exceeds uint32 Roaring limit", id)
	}
	return uint32(id), nil
}

// roaringUnion is the MergeFunc for Badger: OR two serialized Roaring bitmaps.
//
// Badger's MergeFunc cannot return an error, so decode failures must never be turned into a
// silently smaller bitmap. A corrupt stored value is returned unchanged, so loadBitmap (and
// therefore Filter) keeps failing loudly instead of under-reporting members; a corrupt delta
// is dropped and the valid existing value is kept.
func roaringUnion(existingVal, newVal []byte) []byte {
	existing := roaring.New()
	if len(existingVal) > 0 {
		if _, err := existing.ReadFrom(bytes.NewReader(existingVal)); err != nil {
			log.Printf("attribute: corrupt stored bitmap (%d bytes), preserving it unmerged: %v", len(existingVal), err)
			return existingVal
		}
	}
	delta := roaring.New()
	if len(newVal) > 0 {
		if _, err := delta.ReadFrom(bytes.NewReader(newVal)); err != nil {
			log.Printf("attribute: corrupt bitmap delta (%d bytes), dropping it: %v", len(newVal), err)
			return existingVal
		}
	}
	existing.Or(delta)
	var buf bytes.Buffer
	if _, err := existing.WriteTo(&buf); err != nil {
		log.Printf("attribute: serialize merged bitmap: %v", err)
		return existingVal
	}
	return buf.Bytes()
}

func (b *BitmapIndex) getOrCreateOp(tagID uint32) *bg.MergeOperator {
	b.mu.Lock()
	defer b.mu.Unlock()
	if op, ok := b.ops[tagID]; ok {
		return op
	}
	key := badger.EncodeBitmapKey(tagID)
	op := b.store.DB().GetMergeOperator(key, roaringUnion, defaultMergeInterval)
	b.ops[tagID] = op
	return op
}

func loadBitmap(txn *bg.Txn, tagID uint32) (*roaring.Bitmap, error) {
	item, err := txn.Get(badger.EncodeBitmapKey(tagID))
	if err != nil {
		if errors.Is(err, bg.ErrKeyNotFound) {
			return roaring.New(), nil
		}
		return nil, err
	}
	var data []byte
	err = item.Value(func(val []byte) error {
		data = append([]byte(nil), val...)
		return nil
	})
	if err != nil {
		return nil, err
	}
	bm := roaring.New()
	if len(data) == 0 {
		return bm, nil
	}
	if _, err := bm.ReadFrom(bytes.NewReader(data)); err != nil {
		return nil, err
	}
	return bm, nil
}

// AddEdge sends a single-element bitmap delta to the merge operator for each
// tag — no full bitmap load/save per edge.
func (b *BitmapIndex) AddEdge(e *core.Edge) error {
	eid, err := edgeID32(e.ID)
	if err != nil {
		return err
	}
	for _, tagID := range e.AttrIDs {
		delta := roaring.New()
		delta.Add(eid)
		var buf bytes.Buffer
		if _, werr := delta.WriteTo(&buf); werr != nil {
			return werr
		}
		op := b.getOrCreateOp(tagID)
		if aerr := op.Add(buf.Bytes()); aerr != nil {
			return aerr
		}
	}
	return nil
}

// RemoveEdge flushes any pending merge operator for affected tags, then performs
// a traditional load-modify-save. The saved bitmap is marked WithDiscard() so
// that future merge operator reads don't OR in pre-remove versions.
func (b *BitmapIndex) RemoveEdge(e *core.Edge) error {
	eid, err := edgeID32(e.ID)
	if err != nil {
		return err
	}

	b.mu.Lock()
	for _, tagID := range e.AttrIDs {
		if op, ok := b.ops[tagID]; ok {
			op.Stop()
			delete(b.ops, tagID)
		}
	}
	b.mu.Unlock()

	return b.store.DB().Update(func(txn *bg.Txn) error {
		for _, tagID := range e.AttrIDs {
			bm, lerr := loadBitmap(txn, tagID)
			if lerr != nil {
				return lerr
			}
			bm.Remove(eid)
			var buf bytes.Buffer
			if _, werr := bm.WriteTo(&buf); werr != nil {
				return werr
			}
			entry := bg.NewEntry(badger.EncodeBitmapKey(tagID), buf.Bytes()).WithDiscard()
			if serr := txn.SetEntry(entry); serr != nil {
				return serr
			}
		}
		return nil
	})
}

// Filter returns the intersection of bitmaps for each (keyID -> value) pair.
// Empty filter returns (nil, ErrEmptyFilter).
func (b *BitmapIndex) Filter(attributes map[uint32]string) (*roaring.Bitmap, error) {
	if len(attributes) == 0 {
		return nil, ErrEmptyFilter
	}
	var out *roaring.Bitmap
	for keyID, val := range attributes {
		tagID, ok := b.registry.TagIDForKeyValue(keyID, val)
		if !ok {
			return roaring.New(), nil
		}
		bm, err := b.GetBitmap(tagID)
		if err != nil {
			return nil, err
		}
		if out == nil {
			out = bm.Clone()
		} else {
			out.And(bm)
		}
	}
	if out == nil {
		return roaring.New(), nil
	}
	return out, nil
}

// ErrEmptyFilter is returned when Filter receives no constraints.
var ErrEmptyFilter = errors.New("attribute: empty filter")

// GetBitmap returns the current Roaring Bitmap for a tag ID. If a merge
// operator is active for this tag, it reads through the operator (which
// correctly merges all un-compacted versions). Otherwise falls back to a
// direct Badger read.
func (b *BitmapIndex) GetBitmap(tagID uint32) (*roaring.Bitmap, error) {
	b.mu.Lock()
	op, hasOp := b.ops[tagID]
	b.mu.Unlock()

	if hasOp {
		data, err := op.Get()
		if err != nil {
			if errors.Is(err, bg.ErrKeyNotFound) {
				return roaring.New(), nil
			}
			return nil, err
		}
		bm := roaring.New()
		if len(data) > 0 {
			if _, rerr := bm.ReadFrom(bytes.NewReader(data)); rerr != nil {
				return nil, rerr
			}
		}
		return bm, nil
	}

	var bm *roaring.Bitmap
	err := b.store.DB().View(func(txn *bg.Txn) error {
		var lerr error
		bm, lerr = loadBitmap(txn, tagID)
		return lerr
	})
	return bm, err
}

// PutBitmap persists a bitmap directly (advanced use / tests).
func (b *BitmapIndex) PutBitmap(tagID uint32, bm *roaring.Bitmap) error {
	return b.store.DB().Update(func(txn *bg.Txn) error {
		var buf bytes.Buffer
		if _, err := bm.WriteTo(&buf); err != nil {
			return err
		}
		return txn.Set(badger.EncodeBitmapKey(tagID), buf.Bytes())
	})
}
