package memory

import (
	"encoding/binary"
	"hash/fnv"
	"strings"
)

// Embedder turns text into a dense float32 query / document embedding.
type Embedder interface {
	Embed(text string) ([]float32, error)
	Dims() int
}

// MockEmbedder is deterministic and keyword-aware: any registered keyword substring
// overwrites the leading dimensions with a fixed pattern so related texts cluster in HNSW.
type MockEmbedder struct {
	dims     int
	keywords map[string][]float32 // keyword -> prefix to copy (len <= dims)
}

// NewMockEmbedder builds a mock embedder. keywords maps substrings (lowercase match) to
// prefix vectors (first len(values) dimensions; rest filled via hash).
func NewMockEmbedder(dims int, keywords map[string][]float32) *MockEmbedder {
	if keywords == nil {
		keywords = make(map[string][]float32)
	}
	return &MockEmbedder{dims: dims, keywords: keywords}
}

// Dims returns the embedding dimensionality.
func (m *MockEmbedder) Dims() int { return m.dims }

// Embed returns a normalized-ish vector in [-1,1] suitable for QuantizeSQ8.
func (m *MockEmbedder) Embed(text string) ([]float32, error) {
	d := m.dims
	out := make([]float32, d)
	lower := strings.ToLower(text)

	// Keyword injection: first match wins; copies prefix pattern.
	prefixLen := 0
	for kw, prefix := range m.keywords {
		if kw == "" {
			continue
		}
		if !strings.Contains(lower, strings.ToLower(kw)) {
			continue
		}
		for i := 0; i < len(prefix) && i < d; i++ {
			out[i] = prefix[i]
		}
		prefixLen = len(prefix)
		if prefixLen > d {
			prefixLen = d
		}
		break
	}

	h := fnv.New64a()
	_, _ = h.Write([]byte(text))
	seed := h.Sum64()
	var buf [8]byte
	for i := prefixLen; i < d; i++ {
		binary.LittleEndian.PutUint64(buf[:], seed+uint64(i)*0x9E3779B97F4A7C15)
		x := float32(int64(binary.LittleEndian.Uint64(buf[:])%10000))/5000.0 - 1.0
		out[i] = x
	}
	return out, nil
}
