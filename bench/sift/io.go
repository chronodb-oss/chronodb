package main

import (
	"encoding/binary"
	"fmt"
	"io"
	"math"
	"os"
)

// FvecsReader streams float32 vectors from a .fvecs file (little-endian:
// uint32 dimension per vector, then dim float32 components).
type FvecsReader struct {
	r   *os.File
	raw []byte // reused read buffer
}

// OpenFvecs opens path for sequential reading.
func OpenFvecs(path string) (*FvecsReader, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	return &FvecsReader{r: f}, nil
}

// Close releases the file.
func (f *FvecsReader) Close() error { return f.r.Close() }

// NextInto reads one vector into dst (resized as needed). Returns dimension d or io.EOF.
func (f *FvecsReader) NextInto(dst *[]float32) (d int, err error) {
	var dim uint32
	if err = binary.Read(f.r, binary.LittleEndian, &dim); err != nil {
		return 0, err
	}
	need := int(dim) * 4
	if cap(f.raw) < need {
		f.raw = make([]byte, need)
	} else {
		f.raw = f.raw[:need]
	}
	if _, err = io.ReadFull(f.r, f.raw); err != nil {
		return 0, err
	}
	if cap(*dst) < int(dim) {
		*dst = make([]float32, dim)
	} else {
		*dst = (*dst)[:dim]
	}
	for i := 0; i < int(dim); i++ {
		(*dst)[i] = math.Float32frombits(binary.LittleEndian.Uint32(f.raw[i*4:]))
	}
	return int(dim), nil
}

// ScanFvecsMinMax streams the file once and returns global min/max component,
// vector dimension, and vector count.
func ScanFvecsMinMax(path string) (min, max float32, dim int, count int64, err error) {
	fr, err := OpenFvecs(path)
	if err != nil {
		return 0, 0, 0, 0, err
	}
	defer func() { _ = fr.Close() }() // read-only

	var v []float32
	first := true
	for {
		d, err := fr.NextInto(&v)
		if err == io.EOF {
			break
		}
		if err != nil {
			return 0, 0, 0, 0, err
		}
		if dim == 0 {
			dim = d
		} else if d != dim {
			return 0, 0, 0, 0, fmt.Errorf("fvecs: dimension changed from %d to %d", dim, d)
		}
		for _, x := range v {
			if first {
				min, max = x, x
				first = false
			} else {
				if x < min {
					min = x
				}
				if x > max {
					max = x
				}
			}
		}
		count++
	}
	return min, max, dim, count, nil
}

// IvecsReader streams int32 vectors from a .ivecs file (same layout as .fvecs).
type IvecsReader struct {
	r   *os.File
	raw []byte
}

// OpenIvecs opens path for sequential reading.
func OpenIvecs(path string) (*IvecsReader, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	return &IvecsReader{r: f}, nil
}

func (f *IvecsReader) Close() error { return f.r.Close() }

// NextInto reads one row into dst (neighbor IDs as int32).
func (f *IvecsReader) NextInto(dst *[]int32) (d int, err error) {
	var dim uint32
	if err = binary.Read(f.r, binary.LittleEndian, &dim); err != nil {
		return 0, err
	}
	need := int(dim) * 4
	if cap(f.raw) < need {
		f.raw = make([]byte, need)
	} else {
		f.raw = f.raw[:need]
	}
	if _, err = io.ReadFull(f.r, f.raw); err != nil {
		return 0, err
	}
	if cap(*dst) < int(dim) {
		*dst = make([]int32, dim)
	} else {
		*dst = (*dst)[:dim]
	}
	for i := 0; i < int(dim); i++ {
		(*dst)[i] = int32(binary.LittleEndian.Uint32(f.raw[i*4:]))
	}
	return int(dim), nil
}

// ReadAllFvecs loads an entire .fvecs file into memory (for small files e.g. queries).
func ReadAllFvecs(path string) (out [][]float32, err error) {
	fr, err := OpenFvecs(path)
	if err != nil {
		return nil, err
	}
	defer func() { _ = fr.Close() }() // read-only
	var v []float32
	for {
		_, err := fr.NextInto(&v)
		if err == io.EOF {
			break
		}
		if err != nil {
			return nil, err
		}
		row := make([]float32, len(v))
		copy(row, v)
		out = append(out, row)
	}
	return out, nil
}

// ReadAllIvecs loads an entire .ivecs file into memory.
func ReadAllIvecs(path string) (out [][]int32, err error) {
	fr, err := OpenIvecs(path)
	if err != nil {
		return nil, err
	}
	defer func() { _ = fr.Close() }() // read-only
	var v []int32
	for {
		_, err := fr.NextInto(&v)
		if err == io.EOF {
			break
		}
		if err != nil {
			return nil, err
		}
		row := make([]int32, len(v))
		copy(row, v)
		out = append(out, row)
	}
	return out, nil
}

// ReadFvecAt returns the i-th vector (0-based) from a .fvecs file by sequential scan.
func ReadFvecAt(path string, index int) ([]float32, error) {
	if index < 0 {
		return nil, fmt.Errorf("fvecs: negative index %d", index)
	}
	fr, err := OpenFvecs(path)
	if err != nil {
		return nil, err
	}
	defer func() { _ = fr.Close() }() // read-only
	var buf []float32
	for i := 0; ; i++ {
		_, err := fr.NextInto(&buf)
		if err == io.EOF {
			return nil, fmt.Errorf("fvecs: index %d past end of file", index)
		}
		if err != nil {
			return nil, err
		}
		if i == index {
			out := make([]float32, len(buf))
			copy(out, buf)
			return out, nil
		}
	}
}
