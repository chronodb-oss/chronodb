package attribute

import (
	"errors"
	"fmt"
	"strings"
	"sync"

	"github.com/chronodb-oss/chronodb/internal/storage/badger"
	bg "github.com/dgraph-io/badger/v4"
)

// Registry internalizes attribute key names and "key:value" tag strings to compact uint32 IDs.
type Registry struct {
	mu sync.RWMutex

	forward map[string]uint32 // "key:value" -> tagID
	reverse map[uint32]string // tagID -> "key:value"

	keys    map[string]uint32 // attribute key name -> keyID
	revKeys map[uint32]string // keyID -> attribute key name

	nextTag uint32
	nextKey uint32

	store *badger.Store
}

// NewRegistry creates a registry. Call Hydrate after Open if the DB may already contain mappings.
func NewRegistry(store *badger.Store) *Registry {
	return &Registry{
		forward: make(map[string]uint32),
		reverse: make(map[uint32]string),
		keys:    make(map[string]uint32),
		revKeys: make(map[uint32]string),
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
	if key == "" {
		return 0, errors.New("attribute: empty key")
	}
	r.mu.Lock()
	defer r.mu.Unlock()

	if id, ok := r.keys[key]; ok {
		return id, nil
	}
	id := r.nextKey
	for r.isKeyIDUsedLocked(id) {
		id++
	}
	r.nextKey = id + 1
	r.keys[key] = id
	r.revKeys[id] = key

	val := []byte(key)
	if err := r.store.DB().Update(func(txn *bg.Txn) error {
		return txn.Set(badger.EncodeKeyNameKey(id), val)
	}); err != nil {
		delete(r.keys, key)
		delete(r.revKeys, id)
		return 0, fmt.Errorf("persist key name: %w", err)
	}
	return id, nil
}

func (r *Registry) isKeyIDUsedLocked(id uint32) bool {
	_, ok := r.revKeys[id]
	return ok
}

// InternTag allocates or returns the tag ID for a key:value pair.
func (r *Registry) InternTag(key, value string) (uint32, error) {
	if key == "" {
		return 0, errors.New("attribute: empty key")
	}
	r.mu.Lock()
	defer r.mu.Unlock()

	c := compoundKey(key, value)
	if id, ok := r.forward[c]; ok {
		return id, nil
	}
	id := r.nextTag
	for r.isTagIDUsedLocked(id) {
		id++
	}
	r.nextTag = id + 1
	r.forward[c] = id
	r.reverse[id] = c

	val := []byte(c)
	if err := r.store.DB().Update(func(txn *bg.Txn) error {
		return txn.Set(badger.EncodeRegistryTagKey(id), val)
	}); err != nil {
		delete(r.forward, c)
		delete(r.reverse, id)
		return 0, fmt.Errorf("persist tag: %w", err)
	}
	return id, nil
}

func (r *Registry) isTagIDUsedLocked(id uint32) bool {
	_, ok := r.reverse[id]
	return ok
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

// Hydrate reloads a: and k: keys from Badger into memory.
func (r *Registry) Hydrate() error {
	r.mu.Lock()
	defer r.mu.Unlock()

	maxTag := uint32(0)
	maxKey := uint32(0)

	err := r.store.DB().View(func(txn *bg.Txn) error {
		opts := bg.DefaultIteratorOptions
		opts.Prefix = badger.PrefixRegistryTag
		it := txn.NewIterator(opts)
		defer it.Close()
		prefix := badger.PrefixRegistryTag
		for it.Seek(prefix); it.ValidForPrefix(prefix); it.Next() {
			item := it.Item()
			tid := badger.DecodeRegistryTagKey(item.Key())
			if tid > maxTag {
				maxTag = tid
			}
			err := item.Value(func(val []byte) error {
				s := string(val)
				r.forward[s] = tid
				r.reverse[tid] = s
				return nil
			})
			if err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		return err
	}

	err = r.store.DB().View(func(txn *bg.Txn) error {
		opts := bg.DefaultIteratorOptions
		opts.Prefix = badger.PrefixKeyName
		it := txn.NewIterator(opts)
		defer it.Close()
		prefix := badger.PrefixKeyName
		for it.Seek(prefix); it.ValidForPrefix(prefix); it.Next() {
			item := it.Item()
			kid := badger.DecodeKeyNameKey(item.Key())
			if kid > maxKey {
				maxKey = kid
			}
			err := item.Value(func(val []byte) error {
				s := string(val)
				r.keys[s] = kid
				r.revKeys[kid] = s
				return nil
			})
			if err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		return err
	}

	r.nextTag = maxTag + 1
	r.nextKey = maxKey + 1
	return nil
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
