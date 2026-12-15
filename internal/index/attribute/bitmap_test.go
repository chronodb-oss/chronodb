package attribute

import (
	"bytes"
	"testing"

	"github.com/RoaringBitmap/roaring"
)

func serialize(t *testing.T, ids ...uint32) []byte {
	t.Helper()
	var buf bytes.Buffer
	if _, err := roaring.BitmapOf(ids...).WriteTo(&buf); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func decode(t *testing.T, b []byte) *roaring.Bitmap {
	t.Helper()
	bm := roaring.New()
	if _, err := bm.ReadFrom(bytes.NewReader(b)); err != nil {
		t.Fatalf("decode merged bitmap: %v", err)
	}
	return bm
}

func TestRoaringUnion(t *testing.T) {
	got := decode(t, roaringUnion(serialize(t, 1, 2), serialize(t, 3)))
	if !got.Equals(roaring.BitmapOf(1, 2, 3)) {
		t.Fatalf("union = %v, want [1 2 3]", got.ToArray())
	}
	got = decode(t, roaringUnion(nil, serialize(t, 7)))
	if !got.Equals(roaring.BitmapOf(7)) {
		t.Fatalf("union into empty = %v, want [7]", got.ToArray())
	}
}

// A corrupt stored value must not be replaced by a smaller bitmap (silent member loss).
func TestRoaringUnionPreservesCorruptExisting(t *testing.T) {
	corrupt := []byte{0xde, 0xad, 0xbe, 0xef, 0x01}
	if got := roaringUnion(corrupt, serialize(t, 3)); !bytes.Equal(got, corrupt) {
		t.Fatalf("corrupt existing value was rewritten: %x", got)
	}
}

func TestRoaringUnionDropsCorruptDelta(t *testing.T) {
	existing := serialize(t, 1, 2)
	got := decode(t, roaringUnion(existing, []byte{0xde, 0xad}))
	if !got.Equals(roaring.BitmapOf(1, 2)) {
		t.Fatalf("existing members lost on corrupt delta: %v", got.ToArray())
	}
}
