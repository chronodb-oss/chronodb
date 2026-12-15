package vector

// IndexType selects which HNSW backing store to use.
type IndexType int

const (
	HNSW_SQ8  IndexType = iota // int8 quantized
	HNSW_FLAT                  // raw float32
)

// MetricType selects the distance metric for HNSW.
type MetricType int

const (
	L2 MetricType = iota
	Cosine
)

// IndexConfig is declarative configuration for TemporalVectorIndex / HNSW graphs.
type IndexConfig struct {
	Type           IndexType
	Metric         MetricType
	M              int
	EfConstruction int
	EfSearch       int
}

// DefaultConfig matches prior NewGraph()+NewTemporalVectorIndex defaults: SQ8 cosine, M=16.
func DefaultConfig() IndexConfig {
	return IndexConfig{
		Type:           HNSW_SQ8,
		Metric:         Cosine,
		M:              16,
		EfConstruction: 200,
		EfSearch:       64,
	}
}
