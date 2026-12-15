package hnsw

import (
	"math"
)

// DistanceFunc compares two int8 vectors (SQ8). Smaller is closer.
type DistanceFunc func(a, b []int8) float32

// CosineDistance returns 1 - cos_sim for unit vectors; for general vectors uses
// dot/(||a||*||b||). Range [0, 2] in worst case; identical vectors -> 0.
func CosineDistance(a, b []int8) float32 {
	if len(a) != len(b) {
		panic("hnsw: dimension mismatch")
	}
	var dot int64
	var na, nb int64
	for i := range a {
		ai := int64(a[i])
		bi := int64(b[i])
		dot += ai * bi
		na += ai * ai
		nb += bi * bi
	}
	if na == 0 || nb == 0 {
		return 1
	}
	cos := float64(dot) / (math.Sqrt(float64(na)) * math.Sqrt(float64(nb)))
	if cos > 1 {
		cos = 1
	} else if cos < -1 {
		cos = -1
	}
	return float32(1 - cos)
}

// EuclideanDistance is L2 distance.
func EuclideanDistance(a, b []int8) float32 {
	if len(a) != len(b) {
		panic("hnsw: dimension mismatch")
	}
	var sum int64
	for i := range a {
		d := int64(a[i]) - int64(b[i])
		sum += d * d
	}
	return float32(math.Sqrt(float64(sum)))
}

// EuclideanFloat32 is L2 distance on raw float32 vectors.
func EuclideanFloat32(a, b []float32) float32 {
	return euclideanFloat32L2(a, b)
}

// CosineFloat32 returns 1 - cos_sim for float32 vectors (same semantics as CosineDistance on int8).
func CosineFloat32(a, b []float32) float32 {
	if len(a) != len(b) {
		panic("hnsw: dimension mismatch")
	}
	_ = a[len(b)-1]
	var dot, na, nb float32
	for i := range a {
		ai := a[i]
		bi := b[i]
		dot += ai * bi
		na += ai * ai
		nb += bi * bi
	}
	if na == 0 || nb == 0 {
		return 1
	}
	cos := float64(dot) / (math.Sqrt(float64(na)) * math.Sqrt(float64(nb)))
	if cos > 1 {
		cos = 1
	} else if cos < -1 {
		cos = -1
	}
	return float32(1 - cos)
}
