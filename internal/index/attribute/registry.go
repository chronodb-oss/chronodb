package attribute

import (
	"errors"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"

	"github.com/chronodb-oss/chronodb/internal/storage/badger"
	bg "github.com/dgraph-io/badger/v4"
)

// ErrTagKey is returned for a tag key that is empty or contains ':'.
var ErrTagKey = errors.New("attribute: tag key must be non-empty and must not contain ':'")

// Registry internalizes attribute key names, "key:value" tag strings, and relation names to
// compact IDs.
type Registry struct {
	internMu sync.Mutex   // serializes allocation, which waits for the disk
	mu       sync.RWMutex // guards the maps; never held during a write to the store

	forward map[string]uint32 // "key:value" -> tagID
	reverse map[uint32]string // tagID -> "key:value"

	keys    map[string]uint32 // attribute key name -> keyID
	revKeys map[uint32]string // keyID -> attribute key name

	nextTag uint32 // guarded by internMu, as is nextKey
	nextKey uint32

	relations     map[string]uint16
	relationNames map[uint16]string
	relationUsed  [1 << 16]atomic.Bool // IDs that some edge has

	store *badger.Store
}

// NewRegistry creates a registry. Call Hydrate after Open if the DB may already contain mappings.
func NewRegistry(store *badger.Store) *Registry {
	return &Registry{
		forward: make(map[string]uint32),
		reverse: make(map[uint32]string),
		keys:    make(map[string]uint32),
		revKeys: make(map[uint32]string),

		relations:     make(map[string]uint16),
		relationNames: make(map[uint16]string),

		nextTag: 1,
		nextKey: 1,
		store:   store,
	}
}

// compoundKey builds the canonical registry string for a key:value pair.
func compoundKey(key, value string) string {
	return key + ":" + value
}

// InternKey allocates or returns the uint32 ID for an attribute key name (e.g. "customer_type").
func (r *Registry) InternKey(key string) (uint32, error) {
	if err := CheckTagKey(key); err != nil {
		return 0, err
	}
	r.internMu.Lock()
	defer r.internMu.Unlock()
	r.mu.RLock()
	id, ok := r.keys[key]
	r.mu.RUnlock()
	if ok {
		return id, nil
	}
	id = r.nextKey
	if err := r.store.DB().Update(func(txn *bg.Txn) error {
		return txn.Set(badger.EncodeKeyNameKey(id), []byte(key))
	}); err != nil {
		return 0, fmt.Errorf("persist key name: %w", err)
	}
	r.nextKey++
	r.mu.Lock()
	r.keys[key], r.revKeys[id] = id, key
	r.mu.Unlock()
	return id, nil
}

// Tag is one key:value pair.
type Tag struct{ Key, Value string }

// InternTag allocates or returns the tag ID for a key:value pair.
func (r *Registry) InternTag(key, value string) (uint32, error) {
	ids, err := r.InternTags([]Tag{{key, value}})
	if err != nil {
		return 0, err
	}
	return ids[0], nil
}

// InternTags returns the ID of each tag, allocating and persisting the new ones in one write.
func (r *Registry) InternTags(tags []Tag) ([]uint32, error) {
	for _, t := range tags {
		if err := CheckTagKey(t.Key); err != nil {
			return nil, err
		}
	}
	if len(tags) == 0 {
		return nil, nil
	}
	r.internMu.Lock()
	defer r.internMu.Unlock()

	ids := make([]uint32, len(tags))
	fresh := make(map[string]uint32)
	r.mu.RLock()
	next := r.nextTag
	for i, t := range tags {
		c := compoundKey(t.Key, t.Value)
		id, ok := r.forward[c]
		if !ok {
			id, ok = fresh[c]
		}
		if !ok {
			id = next
			fresh[c] = id
			next++
		}
		ids[i] = id
	}
	r.mu.RUnlock()
	if len(fresh) == 0 {
		return ids, nil
	}
	wb := r.store.DB().NewWriteBatch()
	defer wb.Cancel()
	for c, id := range fresh {
		if err := wb.Set(badger.EncodeRegistryTagKey(id), []byte(c)); err != nil {
			return nil, fmt.Errorf("persist tags: %w", err)
		}
	}
	if err := wb.Flush(); err != nil {
		return nil, fmt.Errorf("persist tags: %w", err)
	}
	r.nextTag = next
	r.mu.Lock()
	for c, id := range fresh {
		r.forward[c], r.reverse[id] = id, c
	}
	r.mu.Unlock()
	return ids, nil
}

// CheckTagKey rejects keys that would make "key:value" ambiguous.
func CheckTagKey(key string) error {
	if key == "" || strings.Contains(key, ":") {
		return fmt.Errorf("%w: %q", ErrTagKey, key)
	}
	return nil
}

// TagID returns the ID of a tag without allocating one. ok is false when no edge can carry it.
func (r *Registry) TagID(t Tag) (id uint32, ok bool) {
	if CheckTagKey(t.Key) != nil {
		return 0, false
	}
	r.mu.RLock()
	defer r.mu.RUnlock()
	id, ok = r.forward[compoundKey(t.Key, t.Value)]
	return id, ok
}

// ResolveTag returns the original "key:value" string for a tag ID.
func (r *Registry) ResolveTag(tagID uint32) (string, bool) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	s, ok := r.reverse[tagID]
	return s, ok
}

// TagIDForKeyValue returns the tag ID for (keyID, value) using the key-name registry.
func (r *Registry) TagIDForKeyValue(keyID uint32, value string) (uint32, bool) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	keyName, ok := r.revKeys[keyID]
	if !ok {
		return 0, false
	}
	c := compoundKey(keyName, value)
	id, ok := r.forward[c]
	return id, ok
}

// KeyName returns the attribute key string for a key ID.
func (r *Registry) KeyName(keyID uint32) (string, bool) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	s, ok := r.revKeys[keyID]
	return s, ok
}

// Hydrate reloads the tag, key, and relation dictionaries from Badger into memory.
func (r *Registry) Hydrate() error {
	r.internMu.Lock()
	defer r.internMu.Unlock()
	r.mu.Lock()
	defer r.mu.Unlock()
	if err := r.store.StreamKeys(badger.PrefixRegistryTag, func(k, v []byte) error {
		id, s := badger.DecodeRegistryTagKey(k), string(v)
		r.forward[s], r.reverse[id] = id, s
		r.nextTag = max(r.nextTag, id+1)
		return nil
	}); err != nil {
		return err
	}
	if err := r.store.StreamKeys(badger.PrefixKeyName, func(k, v []byte) error {
		id, s := badger.DecodeKeyNameKey(k), string(v)
		r.keys[s], r.revKeys[id] = id, s
		r.nextKey = max(r.nextKey, id+1)
		return nil
	}); err != nil {
		return err
	}
	return r.store.StreamKeys(badger.PrefixRelation, func(k, v []byte) error {
		id, s := badger.DecodeRelationKey(k), string(v)
		r.relations[s], r.relationNames[id] = id, s
		return nil
	})
}

// Close releases registry-related resources. Today the Registry holds only
// in-memory maps and a store pointer; Badger merge operators for bitmaps live
// on BitmapIndex and are stopped by CompositeIndexer.Close before the store closes.
func (r *Registry) Close() {
	if r == nil {
		return
	}
}

// SplitCompound splits "key:value" on the first ':' (value may contain ':').
func SplitCompound(s string) (key, value string, ok bool) {
	i := strings.IndexByte(s, ':')
	if i <= 0 {
		return "", "", false
	}
	return s[:i], s[i+1:], true
}
