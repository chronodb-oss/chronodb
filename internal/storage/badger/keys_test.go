package badger

import (
	"bytes"
	"math"
	"testing"
)

func TestEdgeKeyRoundTrip(t *testing.T) {
	for _, id := range []uint64{0, 1, 42, math.MaxUint64} {
		key := EncodeEdgeKey(id)
		if !bytes.HasPrefix(key, PrefixEdge) {
			t.Fatalf("edge key missing prefix for id=%d", id)
		}
		got := DecodeEdgeKey(key)
		if got != id {
			t.Errorf("DecodeEdgeKey: want %d, got %d", id, got)
		}
	}
}

func TestGraphKeyRoundTrip(t *testing.T) {
	src, rel, tgt := uint64(100), uint16(7), uint64(200)
	key := EncodeGraphKey(src, rel, tgt, 1)
	if !bytes.HasPrefix(key, PrefixGraph) {
		t.Fatal("graph key missing prefix")
	}
	gs, gr, gt := DecodeGraphKey(key)
	if gs != src || gr != rel || gt != tgt {
		t.Errorf("DecodeGraphKey: want (%d,%d,%d), got (%d,%d,%d)", src, rel, tgt, gs, gr, gt)
	}
}

func TestReverseGraphKeyRoundTrip(t *testing.T) {
	tgt, rel, src := uint64(200), uint16(7), uint64(100)
	key := EncodeReverseGraphKey(tgt, rel, src, 1)
	if !bytes.HasPrefix(key, PrefixReverseGraph) {
		t.Fatal("reverse graph key missing prefix")
	}
	gt, gr, gs := DecodeReverseGraphKey(key)
	if gt != tgt || gr != rel || gs != src {
		t.Errorf("DecodeReverseGraphKey: want (%d,%d,%d), got (%d,%d,%d)", tgt, rel, src, gt, gr, gs)
	}
}

func TestTemporalKeyRoundTrip(t *testing.T) {
	vf, id := int64(1700000000000000000), uint64(42)
	key := EncodeTemporalKey(vf, id)
	if !bytes.HasPrefix(key, PrefixTemporal) {
		t.Fatal("temporal key missing prefix")
	}
	gvf, gid := DecodeTemporalKey(key)
	if gvf != vf || gid != id {
		t.Errorf("DecodeTemporalKey: want (%d,%d), got (%d,%d)", vf, id, gvf, gid)
	}
}

func TestCommitKeyRoundTrip(t *testing.T) {
	ct, id := int64(1700000000000000000), uint64(99)
	key := EncodeCommitKey(ct, id)
	if !bytes.HasPrefix(key, PrefixCommit) {
		t.Fatal("commit key missing prefix")
	}
	gct, gid := DecodeCommitKey(key)
	if gct != ct || gid != id {
		t.Errorf("DecodeCommitKey: want (%d,%d), got (%d,%d)", ct, id, gct, gid)
	}
}

func TestGraphKeyLexicographicOrder(t *testing.T) {
	k1 := EncodeGraphKey(1, 0, 10, 1)
	k2 := EncodeGraphKey(1, 0, 20, 1)
	k3 := EncodeGraphKey(2, 0, 1, 1)

	if bytes.Compare(k1, k2) >= 0 {
		t.Error("expected k1 < k2 (same source, smaller target)")
	}
	if bytes.Compare(k2, k3) >= 0 {
		t.Error("expected k2 < k3 (smaller source)")
	}
}

func TestTemporalKeyLexicographicOrder(t *testing.T) {
	k1 := EncodeTemporalKey(1000, 1)
	k2 := EncodeTemporalKey(2000, 1)
	k3 := EncodeTemporalKey(2000, 2)

	if bytes.Compare(k1, k2) >= 0 {
		t.Error("expected k1 < k2 (earlier timestamp)")
	}
	if bytes.Compare(k2, k3) >= 0 {
		t.Error("expected k2 < k3 (same timestamp, smaller ID)")
	}
}

func TestGraphPrefixForSource(t *testing.T) {
	prefix := GraphPrefixForSource(42)
	full := EncodeGraphKey(42, 7, 100, 1)
	if !bytes.HasPrefix(full, prefix) {
		t.Error("full graph key should start with source prefix")
	}
	other := EncodeGraphKey(43, 7, 100, 1)
	if bytes.HasPrefix(other, prefix) {
		t.Error("graph key for different source should NOT start with source=42 prefix")
	}
}

func TestRegistryTagKeyRoundTrip(t *testing.T) {
	id := uint32(42)
	key := EncodeRegistryTagKey(id)
	if !bytes.HasPrefix(key, PrefixRegistryTag) {
		t.Fatal("registry tag key missing prefix")
	}
	if DecodeRegistryTagKey(key) != id {
		t.Fatal("DecodeRegistryTagKey mismatch")
	}
}

func TestKeyNameKeyRoundTrip(t *testing.T) {
	id := uint32(7)
	key := EncodeKeyNameKey(id)
	if !bytes.HasPrefix(key, PrefixKeyName) {
		t.Fatal("key name key missing prefix")
	}
	if DecodeKeyNameKey(key) != id {
		t.Fatal("DecodeKeyNameKey mismatch")
	}
}

func TestBitmapKeyRoundTrip(t *testing.T) {
	id := uint32(99)
	key := EncodeBitmapKey(id)
	if !bytes.HasPrefix(key, PrefixBitmap) {
		t.Fatal("bitmap key missing prefix")
	}
	if DecodeBitmapKey(key) != id {
		t.Fatal("DecodeBitmapKey mismatch")
	}
}

func TestReverseGraphPrefixForTarget(t *testing.T) {
	prefix := ReverseGraphPrefixForTarget(200)
	full := EncodeReverseGraphKey(200, 7, 100, 1)
	if !bytes.HasPrefix(full, prefix) {
		t.Error("full reverse graph key should start with target prefix")
	}
	other := EncodeReverseGraphKey(201, 7, 100, 1)
	if bytes.HasPrefix(other, prefix) {
		t.Error("reverse graph key for different target should NOT start with target=200 prefix")
	}
}
