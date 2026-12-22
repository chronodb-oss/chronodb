package hnsw

import "math"

// Metric selects the distance between vectors.
type Metric byte

const (
	MetricCosine Metric = 0 // 1 - cosine similarity, in [0, 2]
	MetricL2     Metric = 1 // Euclidean distance
)

// Internally the index compares vectors by a squared Euclidean distance: between the vectors
// for L2, between their unit-length versions for cosine. It is cheap, orders neighbors the
// same way, and its square root obeys the triangle inequality. reported converts it to the
// distance callers see.
func (m Metric) reported(d float32) float32 {
	if m == MetricL2 {
		return float32(math.Sqrt(float64(d)))
	}
	return d / 2
}

// kernel is the inner loop of a metric: a dot product for cosine, a squared distance for L2.
func kernelFor[T Elem](m Metric) func(a, b []T) float32 {
	var k any
	var zero T
	switch _, isInt8 := any(zero).(int8); {
	case isInt8 && m == MetricL2:
		k = l2Int8
	case isInt8:
		k = dotInt8
	case m == MetricL2:
		k = l2Float32
	default:
		k = dotFloat32
	}
	return k.(func(a, b []T) float32)
}

func dotInt8(a, b []int8) float32 {
	b = b[:len(a)]
	var s0, s1, s2, s3 int32
	i := 0
	for ; i+4 <= len(a); i += 4 {
		x, y := a[i:i+4:i+4], b[i:i+4:i+4]
		s0 += int32(x[0]) * int32(y[0])
		s1 += int32(x[1]) * int32(y[1])
		s2 += int32(x[2]) * int32(y[2])
		s3 += int32(x[3]) * int32(y[3])
	}
	for ; i < len(a); i++ {
		s0 += int32(a[i]) * int32(b[i])
	}
	return float32(int64(s0) + int64(s1) + int64(s2) + int64(s3))
}

func l2Int8(a, b []int8) float32 {
	b = b[:len(a)]
	var s0, s1, s2, s3 int32
	i := 0
	for ; i+4 <= len(a); i += 4 {
		x, y := a[i:i+4:i+4], b[i:i+4:i+4]
		d0, d1 := int32(x[0])-int32(y[0]), int32(x[1])-int32(y[1])
		d2, d3 := int32(x[2])-int32(y[2]), int32(x[3])-int32(y[3])
		s0 += d0 * d0
		s1 += d1 * d1
		s2 += d2 * d2
		s3 += d3 * d3
	}
	for ; i < len(a); i++ {
		d := int32(a[i]) - int32(b[i])
		s0 += d * d
	}
	return float32(int64(s0) + int64(s1) + int64(s2) + int64(s3))
}

func dotFloat32(a, b []float32) float32 {
	b = b[:len(a)]
	var s0, s1, s2, s3 float32
	i := 0
	for ; i+4 <= len(a); i += 4 {
		x, y := a[i:i+4:i+4], b[i:i+4:i+4]
		s0 += x[0] * y[0]
		s1 += x[1] * y[1]
		s2 += x[2] * y[2]
		s3 += x[3] * y[3]
	}
	for ; i < len(a); i++ {
		s0 += a[i] * b[i]
	}
	return s0 + s1 + s2 + s3
}

func l2Float32(a, b []float32) float32 {
	b = b[:len(a)]
	var s0, s1, s2, s3 float32
	i := 0
	for ; i+4 <= len(a); i += 4 {
		x, y := a[i:i+4:i+4], b[i:i+4:i+4]
		d0, d1, d2, d3 := x[0]-y[0], x[1]-y[1], x[2]-y[2], x[3]-y[3]
		s0 += d0 * d0
		s1 += d1 * d1
		s2 += d2 * d2
		s3 += d3 * d3
	}
	for ; i < len(a); i++ {
		d := a[i] - b[i]
		s0 += d * d
	}
	return s0 + s1 + s2 + s3
}

// space computes distances for one element type and metric.
type space[T Elem] struct {
	metric Metric
	kernel func(a, b []T) float32
	dot    func(a, b []T) float32
}

func newSpace[T Elem](m Metric) space[T] {
	return space[T]{metric: m, kernel: kernelFor[T](m), dot: kernelFor[T](MetricCosine)}
}

// scale returns what a vector contributes to its distances besides its elements: the inverse
// of its length for cosine (0 for a zero vector, which is then at distance 1 from everything).
func (s space[T]) scale(v []T) float32 {
	if s.metric == MetricL2 {
		return 0
	}
	n := float64(s.dot(v, v))
	if n == 0 {
		return 0
	}
	return float32(1 / math.Sqrt(n))
}

func (s space[T]) dist(a []T, aScale float32, b []T, bScale float32) float32 {
	k := s.kernel(a, b)
	if s.metric == MetricL2 {
		return k
	}
	return max(0, 2-2*k*aScale*bScale)
}

// distance returns the distance between two vectors as callers see it.
func (s space[T]) distance(a, b []T) float32 {
	if len(a) != len(b) {
		panic("hnsw: dimension mismatch")
	}
	return s.metric.reported(s.dist(a, s.scale(a), b, s.scale(b)))
}

// CosineDistance returns 1 - cos_sim, in [0, 2]. A zero vector is at distance 1 from everything.
func CosineDistance(a, b []int8) float32 { return newSpace[int8](MetricCosine).distance(a, b) }

// EuclideanDistance is L2 distance on SQ8 vectors.
func EuclideanDistance(a, b []int8) float32 { return newSpace[int8](MetricL2).distance(a, b) }

// EuclideanFloat32 is L2 distance on raw float32 vectors.
func EuclideanFloat32(a, b []float32) float32 { return newSpace[float32](MetricL2).distance(a, b) }

// CosineFloat32 is CosineDistance on raw float32 vectors.
func CosineFloat32(a, b []float32) float32 { return newSpace[float32](MetricCosine).distance(a, b) }
