package attribute

import (
	"errors"
	"fmt"
	"math"
	"sync"

	"github.com/RoaringBitmap/roaring"
	"github.com/chronodb-oss/chronodb/internal/core"
)

// ErrEmptyFilter is returned when Filter receives no constraints.
var ErrEmptyFilter = errors.New("attribute: empty filter")

// BitmapIndex maps each tag to the set of edges whose current version carries it.
// Edge IDs must fit in uint32 for Roaring membership (Phase 1 constraint).
//
// The index lives in memory and is derived from the AttrIDs in edge rows, which stay the only
// durable copy. It therefore cannot disagree with the store after a crash.
type BitmapIndex struct {
	registry *Registry

	mu   sync.RWMutex
	tags map[uint32]*roaring.Bitmap
}

// NewBitmapIndex constructs an empty bitmap index using the given registry.
func NewBitmapIndex(reg *Registry) *BitmapIndex {
	return &BitmapIndex{registry: reg, tags: make(map[uint32]*roaring.Bitmap)}
}

// Registry returns the associated tag registry.
func (b *BitmapIndex) Registry() *Registry { return b.registry }

// Apply makes e the current version of its edge. prev is the version it replaced, or nil.
func (b *BitmapIndex) Apply(e, prev *core.Edge) error {
	if e.ID > math.MaxUint32 && len(e.AttrIDs) > 0 {
		return fmt.Errorf("attribute: edge ID %d exceeds uint32 Roaring limit", e.ID)
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if prev != nil {
		b.removeLocked(prev)
	}
	for _, tag := range e.AttrIDs {
		bm, ok := b.tags[tag]
		if !ok {
			bm = roaring.New()
			b.tags[tag] = bm
		}
		bm.Add(uint32(e.ID))
	}
	return nil
}

// Remove drops an edge, given its current version, from every tag it carries.
func (b *BitmapIndex) Remove(e *core.Edge) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.removeLocked(e)
}

func (b *BitmapIndex) removeLocked(e *core.Edge) {
	for _, tag := range e.AttrIDs {
		bm, ok := b.tags[tag]
		if !ok {
			continue
		}
		bm.Remove(uint32(e.ID))
		if bm.IsEmpty() {
			delete(b.tags, tag)
		}
	}
}

// TagIDs resolves each (keyID -> value) pair to its tag ID. ok is false when a pair was never
// interned, in which case no edge can match it.
func (b *BitmapIndex) TagIDs(attributes map[uint32]string) (tags []uint32, ok bool) {
	tags = make([]uint32, 0, len(attributes))
	for keyID, val := range attributes {
		tag, found := b.registry.TagIDForKeyValue(keyID, val)
		if !found {
			return nil, false
		}
		tags = append(tags, tag)
	}
	return tags, true
}

// Filter returns the edges carrying every (keyID -> value) pair.
// Empty filter returns (nil, ErrEmptyFilter).
func (b *BitmapIndex) Filter(attributes map[uint32]string) (*roaring.Bitmap, error) {
	if len(attributes) == 0 {
		return nil, ErrEmptyFilter
	}
	tags, ok := b.TagIDs(attributes)
	if !ok {
		return roaring.New(), nil
	}
	return b.Members(tags), nil
}

// Members returns the edges carrying every tag. The caller owns the result.
func (b *BitmapIndex) Members(tags []uint32) *roaring.Bitmap {
	b.mu.RLock()
	defer b.mu.RUnlock()
	var out *roaring.Bitmap
	for _, tag := range tags {
		bm, ok := b.tags[tag]
		switch {
		case !ok:
			return roaring.New()
		case out == nil:
			out = bm.Clone()
		default:
			out.And(bm)
		}
	}
	if out == nil {
		return roaring.New()
	}
	return out
}
