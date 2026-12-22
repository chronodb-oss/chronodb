package attribute

import (
	"errors"
	"fmt"
	"hash/fnv"
	"strconv"

	"github.com/chronodb-oss/chronodb/internal/storage/badger"
	bg "github.com/dgraph-io/badger/v4"
)

// Edges store their relation as a 16-bit ID, and the registry maps each ID to one name. ID 0
// means "no relation" and has the empty name.
//
// Releases before the dictionary stored a small number as itself and any other name as a 16-bit
// hash, without recording the name. Those IDs are still in old databases, so a name is given the
// ID such a release would have used if no other name has it. Old edges then keep matching it.

// MaxRelationName is the longest relation name in bytes.
const MaxRelationName = 1024

var (
	// ErrRelationName is returned for a relation name that is too long.
	ErrRelationName = errors.New("attribute: relation name too long")
	// ErrRelationsExhausted is returned when all 65,535 relation IDs are taken.
	ErrRelationsExhausted = errors.New("attribute: no relation IDs left")
)

// legacyRelationID returns the ID that releases without a dictionary gave a name.
func legacyRelationID(name string) uint16 {
	if n, err := strconv.ParseUint(name, 10, 16); err == nil {
		return uint16(n)
	}
	h := fnv.New32a()
	h.Write([]byte(name))
	return uint16(h.Sum32())
}

// noRelation reports whether name means the absence of a relation. Older clients write "0".
func noRelation(name string) bool { return name == "" || name == "0" }

// InternRelation returns the ID of a relation name, allocating and persisting one if needed.
func (r *Registry) InternRelation(name string) (uint16, error) {
	if noRelation(name) {
		return 0, nil
	}
	if len(name) > MaxRelationName {
		return 0, fmt.Errorf("%w: %d bytes, limit %d", ErrRelationName, len(name), MaxRelationName)
	}
	r.internMu.Lock()
	defer r.internMu.Unlock()
	r.mu.RLock()
	id, known := r.relations[name]
	found := known
	if !known {
		id, found = r.freeRelationLocked(legacyRelationID(name))
	}
	r.mu.RUnlock()
	if known {
		return id, nil
	}
	if !found {
		return 0, ErrRelationsExhausted
	}

	if err := r.store.DB().Update(func(txn *bg.Txn) error {
		return txn.Set(badger.EncodeRelationKey(id), []byte(name))
	}); err != nil {
		return 0, fmt.Errorf("persist relation: %w", err)
	}
	r.mu.Lock()
	r.relations[name], r.relationNames[id] = id, name
	r.mu.Unlock()
	return id, nil
}

// freeRelationLocked returns preferred if no name has it, or else an ID that neither a name nor
// an edge uses.
func (r *Registry) freeRelationLocked(preferred uint16) (uint16, bool) {
	if _, taken := r.relationNames[preferred]; preferred != 0 && !taken {
		return preferred, true
	}
	for i := uint16(1); i != 0; i++ {
		id := preferred + i
		if _, taken := r.relationNames[id]; id != 0 && !taken && !r.relationUsed[id].Load() {
			return id, true
		}
	}
	return 0, false
}

// RelationID returns the ID of a relation name without allocating one. ok is false when no edge
// can have that relation.
func (r *Registry) RelationID(name string) (id uint16, ok bool) {
	if noRelation(name) {
		return 0, true
	}
	r.mu.RLock()
	defer r.mu.RUnlock()
	if id, ok := r.relations[name]; ok {
		return id, true
	}
	id = legacyRelationID(name)
	_, taken := r.relationNames[id]
	return id, id != 0 && !taken && r.relationUsed[id].Load()
}

// RelationName returns the name of a relation ID. An ID from before the dictionary whose name
// has not been used since is returned as a decimal number.
func (r *Registry) RelationName(id uint16) string {
	if id == 0 {
		return ""
	}
	r.mu.RLock()
	defer r.mu.RUnlock()
	if name, ok := r.relationNames[id]; ok {
		return name
	}
	return strconv.FormatUint(uint64(id), 10)
}

// NoteRelation records that an edge uses id, so that it is not given to an unrelated name.
func (r *Registry) NoteRelation(id uint16) { r.relationUsed[id].Store(true) }
