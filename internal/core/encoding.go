package core

import (
	"encoding/binary"
	"errors"
	"fmt"
	"math"
)

// Binary layout (all BigEndian):
//
//	[ID:8][Source:8][Target:8][Relation:2]
//	[CommitT:8][ValidFrom:8][ValidTo:8]
//	[AttrIDsLen:4][AttrIDs:AttrIDsLen*4]
//	[VectorLen:4][Vector:VectorLen]
//	[PayloadLen:4][Payload:PayloadLen]
//
// Optional trailer (newer edges): [VectorFloatLen:4][VectorFloat: VectorFloatLen * 4 bytes float32 BE]
const fixedSize = 8 + 8 + 8 + 2 + 8 + 8 + 8 // 50 bytes

var (
	ErrBufferTooSmall = errors.New("core: buffer too small to decode edge")
	ErrCorruptData    = errors.New("core: corrupt data in variable-length section")
)

// MarshalSize returns len(Marshal(e)) without encoding.
func MarshalSize(e *Edge) int {
	n := fixedSize + 4 + len(e.AttrIDs)*4 + 4 + len(e.Vector) + 4 + len(e.Payload)
	if len(e.VectorFloat) > 0 {
		n += 4 + len(e.VectorFloat)*4
	}
	return n
}

// Marshal serializes an Edge into a compact binary representation.
func Marshal(e *Edge) ([]byte, error) {
	attrLen := len(e.AttrIDs)
	vecLen := len(e.Vector)
	payLen := len(e.Payload)
	floatN := len(e.VectorFloat)
	buf := make([]byte, MarshalSize(e))

	off := 0
	binary.BigEndian.PutUint64(buf[off:], e.ID)
	off += 8
	binary.BigEndian.PutUint64(buf[off:], e.Source)
	off += 8
	binary.BigEndian.PutUint64(buf[off:], e.Target)
	off += 8
	binary.BigEndian.PutUint16(buf[off:], e.Relation)
	off += 2
	binary.BigEndian.PutUint64(buf[off:], uint64(e.CommitT))
	off += 8
	binary.BigEndian.PutUint64(buf[off:], uint64(e.ValidFrom))
	off += 8
	binary.BigEndian.PutUint64(buf[off:], uint64(e.ValidTo))
	off += 8

	binary.BigEndian.PutUint32(buf[off:], uint32(attrLen))
	off += 4
	for _, aid := range e.AttrIDs {
		binary.BigEndian.PutUint32(buf[off:], aid)
		off += 4
	}

	binary.BigEndian.PutUint32(buf[off:], uint32(vecLen))
	off += 4
	for i, v := range e.Vector {
		buf[off+i] = byte(v)
	}
	off += vecLen

	binary.BigEndian.PutUint32(buf[off:], uint32(payLen))
	off += 4
	copy(buf[off:], e.Payload)
	off += payLen

	if floatN > 0 {
		binary.BigEndian.PutUint32(buf[off:], uint32(floatN))
		off += 4
		for i, f := range e.VectorFloat {
			binary.BigEndian.PutUint32(buf[off+i*4:], math.Float32bits(f))
		}
	}

	return buf, nil
}

// Unmarshal deserializes a binary blob back into an Edge.
func Unmarshal(data []byte) (*Edge, error) { return unmarshal(data, true) }

// UnmarshalIndexed is Unmarshal without copying the payload, for scans that only feed indexes.
func UnmarshalIndexed(data []byte) (*Edge, error) { return unmarshal(data, false) }

func unmarshal(data []byte, withPayload bool) (*Edge, error) {
	if len(data) < fixedSize+4+4+4 {
		return nil, fmt.Errorf("%w: need at least %d bytes, got %d", ErrBufferTooSmall, fixedSize+12, len(data))
	}

	e := &Edge{}
	off := 0

	e.ID = binary.BigEndian.Uint64(data[off:])
	off += 8
	e.Source = binary.BigEndian.Uint64(data[off:])
	off += 8
	e.Target = binary.BigEndian.Uint64(data[off:])
	off += 8
	e.Relation = binary.BigEndian.Uint16(data[off:])
	off += 2
	e.CommitT = int64(binary.BigEndian.Uint64(data[off:]))
	off += 8
	e.ValidFrom = int64(binary.BigEndian.Uint64(data[off:]))
	off += 8
	e.ValidTo = int64(binary.BigEndian.Uint64(data[off:]))
	off += 8

	if off+4 > len(data) {
		return nil, fmt.Errorf("%w: truncated at attr ids length", ErrCorruptData)
	}
	attrLen := int(binary.BigEndian.Uint32(data[off:]))
	off += 4
	if attrLen < 0 || off+attrLen*4 > len(data) {
		return nil, fmt.Errorf("%w: attr ids length %d invalid", ErrCorruptData, attrLen)
	}
	if attrLen > 0 {
		e.AttrIDs = make([]uint32, attrLen)
		for i := 0; i < attrLen; i++ {
			e.AttrIDs[i] = binary.BigEndian.Uint32(data[off:])
			off += 4
		}
	}

	if off+4 > len(data) {
		return nil, fmt.Errorf("%w: truncated at vector length", ErrCorruptData)
	}
	vecLen := int(binary.BigEndian.Uint32(data[off:]))
	off += 4
	if off+vecLen > len(data) {
		return nil, fmt.Errorf("%w: vector length %d exceeds remaining %d bytes", ErrCorruptData, vecLen, len(data)-off)
	}
	if vecLen > 0 {
		e.Vector = make([]int8, vecLen)
		for i := 0; i < vecLen; i++ {
			e.Vector[i] = int8(data[off+i])
		}
	}
	off += vecLen

	if off+4 > len(data) {
		return nil, fmt.Errorf("%w: truncated at payload length", ErrCorruptData)
	}
	payLen := int(binary.BigEndian.Uint32(data[off:]))
	off += 4
	if off+payLen > len(data) {
		return nil, fmt.Errorf("%w: payload length %d exceeds remaining %d bytes", ErrCorruptData, payLen, len(data)-off)
	}
	if payLen > 0 && withPayload {
		e.Payload = make([]byte, payLen)
		copy(e.Payload, data[off:off+payLen])
	}
	off += payLen

	if off+4 <= len(data) {
		nFloat := int(binary.BigEndian.Uint32(data[off:]))
		off += 4
		if nFloat < 0 || off+nFloat*4 > len(data) {
			return nil, fmt.Errorf("%w: float vector length %d invalid", ErrCorruptData, nFloat)
		}
		if nFloat > 0 {
			e.VectorFloat = make([]float32, nFloat)
			for i := 0; i < nFloat; i++ {
				e.VectorFloat[i] = math.Float32frombits(binary.BigEndian.Uint32(data[off:]))
				off += 4
			}
		}
	}

	if off != len(data) {
		return nil, fmt.Errorf("%w: trailing bytes after edge", ErrCorruptData)
	}

	return e, nil
}
