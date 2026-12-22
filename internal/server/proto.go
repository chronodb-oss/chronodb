package server

import (
	"errors"

	chronodbv1 "github.com/chronodb-oss/chronodb/gen/go/chronodb/v1"
	"github.com/chronodb-oss/chronodb/internal/core"
	"github.com/chronodb-oss/chronodb/internal/index/attribute"
	"github.com/chronodb-oss/chronodb/internal/index/vector"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

func (s *Service) edgeToProto(e *core.Edge) *chronodbv1.Edge {
	out := s.edgeToProtoNoVector(e)
	if len(e.VectorFloat) > 0 {
		out.Vector = append([]float32(nil), e.VectorFloat...)
	} else if len(e.Vector) > 0 {
		out.Vector = vector.DequantizeSQ8(e.Vector)
	}
	return out
}

func (s *Service) edgeToProtoNoVector(e *core.Edge) *chronodbv1.Edge {
	return &chronodbv1.Edge{
		Id:        e.ID,
		ValidFrom: e.ValidFrom,
		ValidTo:   e.ValidTo,
		Payload:   append([]byte(nil), e.Payload...),
		Relation:  s.db.Registry().RelationName(e.Relation),
		FromNode:  e.Source,
		ToNode:    e.Target,
		CommitT:   e.CommitT,
		Tags:      s.tagsToProto(e.AttrIDs),
	}
}

func (s *Service) tagsToProto(ids []uint32) []*chronodbv1.Tag {
	var out []*chronodbv1.Tag
	for _, id := range ids {
		compound, _ := s.db.Registry().ResolveTag(id)
		if k, v, ok := attribute.SplitCompound(compound); ok {
			out = append(out, &chronodbv1.Tag{Key: k, Value: v})
		}
	}
	return out
}

// internTags returns the sorted, distinct tag IDs of each list, allocating new ones in one write.
func (s *Service) internTags(lists [][]*chronodbv1.Tag) ([][]uint32, error) {
	var all []attribute.Tag
	for _, l := range lists {
		for _, t := range l {
			all = append(all, attribute.Tag{Key: t.GetKey(), Value: t.GetValue()})
		}
	}
	ids, err := s.db.Registry().InternTags(all)
	if err != nil {
		return nil, dictionaryError(err)
	}
	out := make([][]uint32, len(lists))
	for i, l := range lists {
		out[i], ids = distinct(ids[:len(l)]), ids[len(l):]
	}
	return out, nil
}

// dictionaryError maps a failure to intern a tag or relation to a gRPC status.
func dictionaryError(err error) error {
	switch {
	case errors.Is(err, attribute.ErrTagKey), errors.Is(err, attribute.ErrRelationName):
		return status.Error(codes.InvalidArgument, err.Error())
	case errors.Is(err, attribute.ErrRelationsExhausted):
		return status.Error(codes.ResourceExhausted, err.Error())
	}
	return status.Error(codes.Internal, err.Error())
}
