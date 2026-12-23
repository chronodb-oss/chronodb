package vector

import "fmt"

// IndexType selects which HNSW backing store to use.
type IndexType int

const (
	HNSW_SQ8  IndexType = iota // int8 quantized
	HNSW_FLAT                  // raw float32
)

var indexTypeNames = map[IndexType]string{HNSW_SQ8: "sq8", HNSW_FLAT: "float32"}

func (t IndexType) String() string {
	if name, ok := indexTypeNames[t]; ok {
		return name
	}
	return fmt.Sprintf("IndexType(%d)", int(t))
}

// ParseIndexType is the inverse of IndexType.String.
func ParseIndexType(name string) (IndexType, error) {
	for t, n := range indexTypeNames {
		if n == name {
			return t, nil
		}
	}
	return 0, fmt.Errorf("unknown vector type %q (want sq8 or float32)", name)
}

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
	NoGroups       bool // for measurements only, see hnsw.Index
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
