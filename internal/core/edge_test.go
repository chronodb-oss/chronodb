package core

import (
	"math"
	"reflect"
	"testing"
)

func TestMarshalUnmarshalRoundTrip(t *testing.T) {
	edge := &Edge{
		ID:        42,
		Source:    100,
		Target:    200,
		Relation:  7,
		Vector:    []int8{-128, -1, 0, 1, 127},
		CommitT:   1700000000000000000,
		ValidFrom: 1699000000000000000,
		ValidTo:   CurrentValidTo,
		AttrIDs:   []uint32{1, 2, 0xDEADBEEF},
		Payload:   []byte(`{"role":"user","content":"hello"}`),
	}

	data, err := Marshal(edge)
	if err != nil {
		t.Fatalf("Marshal failed: %v", err)
	}

	got, err := Unmarshal(data)
	if err != nil {
		t.Fatalf("Unmarshal failed: %v", err)
	}

	assertEdgesEqual(t, edge, got)
}

func TestEmptyVectorAndPayload(t *testing.T) {
	edge := &Edge{
		ID:        1,
		Source:    2,
		Target:    3,
		Relation:  0,
		CommitT:   0,
		ValidFrom: 0,
		ValidTo:   CurrentValidTo,
	}

	data, err := Marshal(edge)
	if err != nil {
		t.Fatalf("Marshal failed: %v", err)
	}

	expectedLen := fixedSize + 4 + 4 + 4 // fixed + attrLen(0) + vecLen(0) + payLen(0)
	if len(data) != expectedLen {
		t.Fatalf("expected %d bytes, got %d", expectedLen, len(data))
	}

	got, err := Unmarshal(data)
	if err != nil {
		t.Fatalf("Unmarshal failed: %v", err)
	}

	if got.ID != 1 || got.Source != 2 || got.Target != 3 {
		t.Fatal("field mismatch on empty-payload edge")
	}
	if len(got.AttrIDs) != 0 {
		t.Fatalf("expected empty AttrIDs, got len=%d", len(got.AttrIDs))
	}
	if len(got.Vector) != 0 {
		t.Fatalf("expected empty vector, got len=%d", len(got.Vector))
	}
	if len(got.Payload) != 0 {
		t.Fatalf("expected empty payload, got len=%d", len(got.Payload))
	}
}

func TestMaxValues(t *testing.T) {
	edge := &Edge{
		ID:        math.MaxUint64,
		Source:    math.MaxUint64,
		Target:    math.MaxUint64,
		Relation:  math.MaxUint16,
		CommitT:   math.MaxInt64,
		ValidFrom: math.MinInt64,
		ValidTo:   math.MaxInt64,
		AttrIDs:   []uint32{math.MaxUint32, 0},
		Vector:    []int8{math.MinInt8, math.MaxInt8},
		Payload:   []byte{0xFF, 0x00},
	}

	data, err := Marshal(edge)
	if err != nil {
		t.Fatalf("Marshal failed: %v", err)
	}

	got, err := Unmarshal(data)
	if err != nil {
		t.Fatalf("Unmarshal failed: %v", err)
	}

	assertEdgesEqual(t, edge, got)
}

func TestUnmarshalTruncated(t *testing.T) {
	_, err := Unmarshal([]byte{1, 2, 3})
	if err == nil {
		t.Fatal("expected error on truncated data")
	}
}

func TestIsCurrent(t *testing.T) {
	e := &Edge{ValidTo: CurrentValidTo}
	if !e.IsCurrent() {
		t.Fatal("expected IsCurrent() = true")
	}
	e.ValidTo = 1000
	if e.IsCurrent() {
		t.Fatal("expected IsCurrent() = false")
	}
}

func BenchmarkMarshal(b *testing.B) {
	edge := &Edge{
		ID:        42,
		Source:    100,
		Target:    200,
		Relation:  7,
		Vector:    make([]int8, 128),
		CommitT:   1700000000000000000,
		ValidFrom: 1699000000000000000,
		ValidTo:   CurrentValidTo,
		AttrIDs:   []uint32{1, 2, 3},
		Payload:   make([]byte, 256),
	}
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		_, _ = Marshal(edge)
	}
}

func BenchmarkUnmarshal(b *testing.B) {
	edge := &Edge{
		ID:        42,
		Source:    100,
		Target:    200,
		Relation:  7,
		Vector:    make([]int8, 128),
		CommitT:   1700000000000000000,
		ValidFrom: 1699000000000000000,
		ValidTo:   CurrentValidTo,
		AttrIDs:   []uint32{1, 2, 3},
		Payload:   make([]byte, 256),
	}
	data, _ := Marshal(edge)
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		_, _ = Unmarshal(data)
	}
}

func assertEdgesEqual(t *testing.T, want, got *Edge) {
	t.Helper()
	if got.ID != want.ID {
		t.Errorf("ID: want %d, got %d", want.ID, got.ID)
	}
	if got.Source != want.Source {
		t.Errorf("Source: want %d, got %d", want.Source, got.Source)
	}
	if got.Target != want.Target {
		t.Errorf("Target: want %d, got %d", want.Target, got.Target)
	}
	if got.Relation != want.Relation {
		t.Errorf("Relation: want %d, got %d", want.Relation, got.Relation)
	}
	if got.CommitT != want.CommitT {
		t.Errorf("CommitT: want %d, got %d", want.CommitT, got.CommitT)
	}
	if got.ValidFrom != want.ValidFrom {
		t.Errorf("ValidFrom: want %d, got %d", want.ValidFrom, got.ValidFrom)
	}
	if got.ValidTo != want.ValidTo {
		t.Errorf("ValidTo: want %d, got %d", want.ValidTo, got.ValidTo)
	}
	if !reflect.DeepEqual(got.AttrIDs, want.AttrIDs) {
		t.Errorf("AttrIDs: want %v, got %v", want.AttrIDs, got.AttrIDs)
	}
	if len(got.Vector) != len(want.Vector) {
		t.Fatalf("Vector length: want %d, got %d", len(want.Vector), len(got.Vector))
	}
	for i := range want.Vector {
		if got.Vector[i] != want.Vector[i] {
			t.Errorf("Vector[%d]: want %d, got %d", i, want.Vector[i], got.Vector[i])
		}
	}
	if len(got.Payload) != len(want.Payload) {
		t.Fatalf("Payload length: want %d, got %d", len(want.Payload), len(got.Payload))
	}
	for i := range want.Payload {
		if got.Payload[i] != want.Payload[i] {
			t.Errorf("Payload[%d]: want %d, got %d", i, want.Payload[i], got.Payload[i])
		}
	}
	if !reflect.DeepEqual(got.VectorFloat, want.VectorFloat) {
		t.Errorf("VectorFloat: want %v, got %v", want.VectorFloat, got.VectorFloat)
	}
}

func TestMarshalUnmarshalVectorFloat(t *testing.T) {
	edge := &Edge{
		ID:          1,
		Source:      1,
		Target:      2,
		Relation:    0,
		VectorFloat: []float32{0, 1.5, -2.25, 128},
		CommitT:     1,
		ValidFrom:   0,
		ValidTo:     CurrentValidTo,
	}
	data, err := Marshal(edge)
	if err != nil {
		t.Fatal(err)
	}
	got, err := Unmarshal(data)
	if err != nil {
		t.Fatal(err)
	}
	assertEdgesEqual(t, edge, got)
}

func TestValidAtHalfOpen(t *testing.T) {
	e := &Edge{ValidFrom: 100, ValidTo: 200}
	cases := []struct {
		at   int64
		want bool
	}{
		{99, false},
		{100, true}, // ValidFrom is inclusive
		{199, true},
		{200, false}, // ValidTo is exclusive
	}
	for _, c := range cases {
		if got := e.IsValidAt(c.at); got != c.want {
			t.Errorf("IsValidAt(%d) = %v, want %v", c.at, got, c.want)
		}
	}
	open := &Edge{ValidFrom: 100, ValidTo: CurrentValidTo}
	if !open.IsValidAt(1 << 62) {
		t.Error("current edge should be valid far in the future")
	}
}
