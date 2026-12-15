package vector

import "math"

const sq8Scale = 127.0

// QuantizeSQ8 maps each component from [-1, 1] to [-128, 127] via round(clamp(v)*127).
// Typical for L2-normalized embedding models (OpenAI, Cohere, etc.).
func QuantizeSQ8(vec []float32) []int8 {
	if len(vec) == 0 {
		return nil
	}
	out := make([]int8, len(vec))
	for i, v := range vec {
		if v < -1 {
			v = -1
		} else if v > 1 {
			v = 1
		}
		out[i] = int8(math.Round(float64(v) * sq8Scale))
	}
	return out
}

// DequantizeSQ8 maps SQ8 back to float32 in [-1, 1] via v/127.
func DequantizeSQ8(vec []int8) []float32 {
	if len(vec) == 0 {
		return nil
	}
	out := make([]float32, len(vec))
	inv := float32(1.0 / sq8Scale)
	for i, v := range vec {
		out[i] = float32(v) * inv
	}
	return out
}

// QuantizeSQ8Range linearly maps [min, max] to [-128, 127] per dimension.
// Use when embeddings are not normalized to [-1, 1].
func QuantizeSQ8Range(vec []float32, min, max float32) []int8 {
	if len(vec) == 0 {
		return nil
	}
	if max <= min {
		return make([]int8, len(vec))
	}
	span := max - min
	out := make([]int8, len(vec))
	for i, v := range vec {
		t := (v - min) / span
		if t < 0 {
			t = 0
		} else if t > 1 {
			t = 1
		}
		out[i] = int8(math.Round(float64(t)*255.0) - 128)
	}
	return out
}
