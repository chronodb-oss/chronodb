//go:build amd64 || arm64

package hnsw

import "math"

// 8-wide unrolled L2; float64 reduction then sqrt matches scalar stability better than chained float32.
func euclideanFloat32L2(a, b []float32) float32 {
	if len(a) != len(b) {
		panic("hnsw: dimension mismatch")
	}
	if len(a) == 0 {
		return 0
	}
	_ = a[len(a)-1]
	_ = b[len(b)-1]
	var sum float64
	n := len(a)
	i := 0
	for i+7 < n {
		d0 := float64(a[i+0] - b[i+0])
		d1 := float64(a[i+1] - b[i+1])
		d2 := float64(a[i+2] - b[i+2])
		d3 := float64(a[i+3] - b[i+3])
		d4 := float64(a[i+4] - b[i+4])
		d5 := float64(a[i+5] - b[i+5])
		d6 := float64(a[i+6] - b[i+6])
		d7 := float64(a[i+7] - b[i+7])
		sum += d0*d0 + d1*d1 + d2*d2 + d3*d3 + d4*d4 + d5*d5 + d6*d6 + d7*d7
		i += 8
	}
	for i < n {
		d := float64(a[i] - b[i])
		sum += d * d
		i++
	}
	return float32(math.Sqrt(sum))
}
