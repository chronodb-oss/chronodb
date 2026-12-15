package server

import (
	"fmt"
	"hash/fnv"
	"strconv"

	chronodbv1 "github.com/chronodb-oss/chronodb/gen/go/chronodb/v1"
	"github.com/chronodb-oss/chronodb/internal/core"
	"github.com/chronodb-oss/chronodb/internal/index/vector"
)

func coreEdgeToProto(e *core.Edge) *chronodbv1.Edge {
	var vec []float32
	if len(e.VectorFloat) > 0 {
		vec = append([]float32(nil), e.VectorFloat...)
	} else if len(e.Vector) > 0 {
		vec = vector.DequantizeSQ8(e.Vector)
	}
	return &chronodbv1.Edge{
		Id:        e.ID,
		Vector:    vec,
		ValidFrom: e.ValidFrom,
		ValidTo:   e.ValidTo,
		Payload:   append([]byte(nil), e.Payload...),
		Relation:  fmt.Sprintf("%d", e.Relation),
		FromNode:  e.Source,
		ToNode:    e.Target,
		CommitT:   e.CommitT,
	}
}

// relationID maps a relation to its stored form: small numbers as they are, names by hash.
func relationID(r string) uint16 {
	if r == "" {
		return 0
	}
	if n, err := strconv.ParseUint(r, 10, 16); err == nil {
		return uint16(n)
	}
	h := fnv.New32a()
	h.Write([]byte(r))
	return uint16(h.Sum32())
}
