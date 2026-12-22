package attribute

import (
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
)

// colliding returns two names that releases without a dictionary stored under the same ID.
func colliding() (a, b string) {
	seen := make(map[uint16]string)
	for i := 0; ; i++ {
		name := fmt.Sprintf("rel_%d", i)
		id := legacyRelationID(name)
		if prev, ok := seen[id]; ok && id != 0 {
			return prev, name
		}
		seen[id] = name
	}
}

func intern(t *testing.T, r *Registry, name string) uint16 {
	t.Helper()
	id, err := r.InternRelation(name)
	if err != nil {
		t.Fatalf("intern %q: %v", name, err)
	}
	return id
}

func TestRelationNamesNeverShareAnID(t *testing.T) {
	s := testStore(t)
	r := NewRegistry(s)
	a, b := colliding()
	names := []string{a, b, "7", "007", "works_at"}
	ids := make(map[uint16]string)
	for _, n := range names {
		id := intern(t, r, n)
		if other, dup := ids[id]; dup || id == 0 {
			t.Fatalf("%q got ID %d, already %q", n, id, other)
		}
		ids[id] = n
	}

	again := NewRegistry(s)
	if err := again.Hydrate(); err != nil {
		t.Fatal(err)
	}
	for id, n := range ids {
		if got := again.RelationName(id); got != n {
			t.Errorf("after reopening, ID %d is %q, want %q", id, got, n)
		}
		if got := intern(t, again, n); got != id {
			t.Errorf("after reopening, %q has ID %d, want %d", n, got, id)
		}
	}
}

func TestRelationIDsFromBeforeTheDictionary(t *testing.T) {
	r := NewRegistry(testStore(t))
	a, b := colliding()
	old := legacyRelationID(a)
	r.NoteRelation(old)
	r.NoteRelation(old + 1) // where the search for a free ID would go next

	if got := r.RelationName(old); got != fmt.Sprint(old) {
		t.Errorf("unnamed relation shown as %q", got)
	}
	if id, ok := r.RelationID(a); !ok || id != old {
		t.Errorf("RelationID(%q) = %d, %v; want the old edges' ID %d", a, id, ok, old)
	}
	if _, ok := r.RelationID("never_written"); ok {
		t.Error("a name no edge can have was found")
	}
	if got := intern(t, r, a); got != old {
		t.Errorf("%q got ID %d, want the old edges' ID %d", a, got, old)
	}
	if got := intern(t, r, b); got == old || got == old+1 {
		t.Errorf("%q got ID %d, which other edges use", b, got)
	}
}

func TestRelationLimits(t *testing.T) {
	r := NewRegistry(testStore(t))
	for _, n := range []string{"", "0"} {
		if id := intern(t, r, n); id != 0 {
			t.Errorf("%q got ID %d", n, id)
		}
	}
	if _, err := r.InternRelation(strings.Repeat("x", MaxRelationName+1)); !errors.Is(err, ErrRelationName) {
		t.Errorf("long name: %v", err)
	}
	for id := 1; id < 1<<16; id++ {
		r.relationNames[uint16(id)] = "taken"
	}
	if _, err := r.InternRelation("one_more"); !errors.Is(err, ErrRelationsExhausted) {
		t.Errorf("full dictionary: %v", err)
	}
}

func TestConcurrentInternAgrees(t *testing.T) {
	r := NewRegistry(testStore(t))
	const workers, names = 8, 50
	var got [workers][names][2]uint32
	var wg sync.WaitGroup
	for w := range workers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for n := range names {
				rel, err := r.InternRelation(fmt.Sprintf("r%d", n))
				if err != nil {
					t.Error(err)
				}
				tag, err := r.InternTag("k", fmt.Sprint(n))
				if err != nil {
					t.Error(err)
				}
				got[w][n] = [2]uint32{uint32(rel), tag}
			}
		}()
	}
	wg.Wait()
	for w := range workers {
		if got[w] != got[0] {
			t.Fatalf("worker %d saw different IDs", w)
		}
	}
}

func TestTagKeys(t *testing.T) {
	r := NewRegistry(testStore(t))
	for _, k := range []string{"", "a:b"} {
		if _, err := r.InternTag(k, "v"); !errors.Is(err, ErrTagKey) {
			t.Errorf("key %q: %v", k, err)
		}
	}
	ids, err := r.InternTags([]Tag{{"a", "b:c"}, {"a", ""}, {"a", "b:c"}})
	if err != nil {
		t.Fatal(err)
	}
	if ids[0] != ids[2] || ids[0] == ids[1] {
		t.Errorf("ids %v", ids)
	}
	if s, _ := r.ResolveTag(ids[0]); s != "a:b:c" {
		t.Errorf("tag resolves to %q", s)
	}
}
