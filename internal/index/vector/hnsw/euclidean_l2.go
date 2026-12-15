//go:build !(amd64 || arm64)

package hnsw

import "math"

func euclideanFloat32L2(a, b []float32) float32 {
	if len(a) != len(b) {
		panic("hnsw: dimension mismatch")
	}
	if len(a) == 0 {
		return 0
	}
	_ = a[len(b)-1]
	var sum float32
	for i := range a {
		d := a[i] - b[i]
		sum += d * d
	}
	return float32(math.Sqrt(float64(sum)))
}
