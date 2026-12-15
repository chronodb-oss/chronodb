package vector

import (
	"math"
	"testing"
)

func TestQuantizeSQ8Boundaries(t *testing.T) {
	v := QuantizeSQ8([]float32{-1, 0, 1, -0.5, 0.5})
	if v[0] != -127 { // round(-127) = -127
		t.Errorf("want -127 at -1, got %d", v[0])
	}
	if v[1] != 0 {
		t.Errorf("want 0 at 0, got %d", v[1])
	}
	if v[2] != 127 {
		t.Errorf("want 127 at 1, got %d", v[2])
	}
}

func TestQuantizeSQ8Clamp(t *testing.T) {
	v := QuantizeSQ8([]float32{-2, 3, math.MaxFloat32})
	if v[0] != -127 {
		t.Errorf("clamped -2: got %d", v[0])
	}
	if v[1] != 127 {
		t.Errorf("clamped 3: got %d", v[1])
	}
	if v[2] != 127 {
		t.Errorf("clamped MaxFloat32: got %d", v[2])
	}
}

func TestDequantizeRoundTrip(t *testing.T) {
	orig := []float32{-1, -0.25, 0, 0.25, 1}
	q := QuantizeSQ8(orig)
	back := DequantizeSQ8(q)
	const tol = 1.0 / 127.0
	for i := range orig {
		if math.Abs(float64(orig[i]-back[i])) > tol+1e-6 {
			t.Errorf("idx %d: want ~%v got %v", i, orig[i], back[i])
		}
	}
}

func TestQuantizeSQ8Range(t *testing.T) {
	q := QuantizeSQ8Range([]float32{0, 5, 10}, 0, 10)
	if q[0] != -128 || q[1] != 0 || q[2] != 127 {
		t.Fatalf("QuantizeSQ8Range: %v", q)
	}
}
