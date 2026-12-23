package server

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"math"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	chronodbv1 "github.com/chronodb-oss/chronodb/gen/go/chronodb/v1"
	"github.com/chronodb-oss/chronodb/internal/core"
	"github.com/chronodb-oss/chronodb/internal/engine"
	"github.com/chronodb-oss/chronodb/internal/index"
	"github.com/chronodb-oss/chronodb/internal/index/attribute"
	"github.com/chronodb-oss/chronodb/internal/index/graph"
	"github.com/chronodb-oss/chronodb/internal/index/vector"
	"github.com/chronodb-oss/chronodb/internal/index/vector/hnsw"
	"github.com/chronodb-oss/chronodb/internal/storage/badger"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/peer"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"
)

const (
	maxSessions     = 10_000
	sessionTTL      = 24 * time.Hour
	loginRateWindow = time.Minute
	loginRateMax    = 30 // per client address per window

	// MaxIngestBufferedBytes caps how much of an Ingest stream is held in memory
	// before persistence (vectors + payloads). Matches verify/thresholds.env.
	MaxIngestBufferedBytes = 64 << 20 // 64 MiB
	// MaxNeighborNodes caps GetNeighbors result size.
	MaxNeighborNodes = 4_096

	// tagOverhead is roughly what a buffered tag costs beyond its text.
	tagOverhead = 96

	// Limits on graph walks.
	MaxTraverseDepth     = 10
	MaxTraverseStarts    = 10_000
	defaultTraverseLimit = 1_000
	MaxTraverseLimit     = 10_000
	// maxWalkBytes keeps a response under the 4 MiB that gRPC clients accept by default.
	maxWalkBytes = 3 << 20
)

// Service implements ChronoDB gRPC endpoints backed by engine.DB.
type Service struct {
	chronodbv1.UnimplementedChronoDBServiceServer
	db        *engine.DB
	startedAt time.Time
	mu        sync.RWMutex
	sessions  map[string]sessionState
	settings  *chronodbv1.ConnectionSettings

	loginMu   sync.Mutex
	loginHits map[string][]time.Time // client key -> recent attempt times
}

func New(db *engine.DB) *Service {
	return &Service{
		db:        db,
		startedAt: time.Now(),
		sessions:  make(map[string]sessionState),
		loginHits: make(map[string][]time.Time),
		settings: &chronodbv1.ConnectionSettings{
			GrpcEndpoint:   "http://localhost:50051",
			UseTls:         false,
			ConnectionName: "local dev",
		},
	}
}

type sessionState struct {
	Username  string
	ExpiresAt int64
}

func newSessionToken() (string, error) {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", err
	}
	return hex.EncodeToString(b[:]), nil
}

func (s *Service) sessionForToken(tok string) (sessionState, bool) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	st, ok := s.sessions[tok]
	if !ok {
		return sessionState{}, false
	}
	if st.ExpiresAt <= time.Now().Unix() {
		return sessionState{}, false
	}
	return st, true
}

func (s *Service) Ingest(stream chronodbv1.ChronoDBService_IngestServer) error {
	wantDims := s.db.Indexer().Vectors().ExpectedDims()
	now := time.Now().Unix()
	edges := make([]*core.Edge, 0, 1024)
	ids := make([]uint64, 0, 1024)
	var tags [][]*chronodbv1.Tag // by edge
	tagged := false
	var buffered int
	for {
		req, err := stream.Recv()
		if err == io.EOF {
			break
		}
		if err != nil {
			return err
		}
		for _, in := range req.Edges {
			if len(in.Vector) == 0 {
				return status.Error(codes.InvalidArgument, "edge vector must not be empty")
			}
			if wantDims > 0 && len(in.Vector) != wantDims {
				return status.Errorf(codes.InvalidArgument, "edge vector dimension mismatch: got=%d want=%d", len(in.Vector), wantDims)
			}
			if err := checkVector("edge vector", in.Vector); err != nil {
				return err
			}
			edgeBytes := len(in.Vector)*4 + len(in.Payload)
			for _, t := range in.Tags {
				edgeBytes += len(t.GetKey()) + len(t.GetValue()) + tagOverhead
			}
			if buffered+edgeBytes > MaxIngestBufferedBytes {
				return status.Errorf(codes.ResourceExhausted, "ingest stream exceeds %d byte buffer limit; split into smaller requests", MaxIngestBufferedBytes)
			}
			id := in.Id
			if id > math.MaxUint32 {
				return status.Errorf(codes.InvalidArgument, "edge id %d exceeds max supported id %d", id, uint64(math.MaxUint32))
			}
			if id == 0 {
				id = s.db.NextEdgeID()
				if id == 0 || id > math.MaxUint32 {
					return status.Errorf(codes.ResourceExhausted, "edge id space exhausted")
				}
			} else {
				s.db.ObserveEdgeID(id)
			}
			relation, err := s.db.Registry().InternRelation(in.GetRelation())
			if err != nil {
				return dictionaryError(err)
			}
			validFrom := in.ValidFrom
			if validFrom == 0 {
				validFrom = now
			}
			validTo := in.ValidTo
			if validTo == 0 {
				validTo = core.CurrentValidTo
			}
			fromNode := in.GetFromNode()
			if fromNode == 0 {
				fromNode = id
			}
			toNode := in.GetToNode()
			if toNode == 0 {
				toNode = id
			}
			e := &core.Edge{
				ID:        id,
				Source:    fromNode,
				Target:    toNode,
				Relation:  relation,
				ValidFrom: validFrom,
				ValidTo:   validTo,
				Payload:   append([]byte(nil), in.Payload...),
			}
			s.db.Indexer().Vectors().SetVector(e, in.Vector)
			edges = append(edges, e)
			ids = append(ids, id)
			tags = append(tags, in.Tags)
			tagged = tagged || len(in.Tags) > 0
			buffered += edgeBytes
		}
	}
	if len(edges) == 0 {
		return stream.SendAndClose(&chronodbv1.IngestResponse{})
	}
	if tagged {
		tagIDs, err := s.internTags(tags)
		if err != nil {
			return err
		}
		for i, e := range edges {
			e.AttrIDs = tagIDs[i]
		}
	}
	if err := s.db.Executor().IngestBatch(edges); err != nil {
		return err
	}
	return stream.SendAndClose(&chronodbv1.IngestResponse{Ids: ids})
}

// checkVector rejects vectors that have no usable distance to others: NaN, infinities, and
// values too large to square. One of them in a float32 graph would mislead searches for the rest.
func checkVector(what string, vec []float32) error {
	var sum float32
	for _, v := range vec {
		sum += v * v
	}
	if f := float64(sum); math.IsNaN(f) || math.IsInf(f, 0) {
		return status.Errorf(codes.InvalidArgument, "%s must hold finite numbers of reasonable size", what)
	}
	return nil
}

// MaxSearchK caps k-NN result size to bound memory (HNSW buffers scale with k).
const MaxSearchK = 10_000

func (s *Service) Search(ctx context.Context, req *chronodbv1.SearchRequest) (*chronodbv1.SearchResponse, error) {
	if req == nil {
		return &chronodbv1.SearchResponse{}, nil
	}
	if req.AsOf < 0 {
		return nil, status.Error(codes.InvalidArgument, "as_of must not be negative")
	}
	if len(req.QueryVector) == 0 {
		return nil, status.Error(codes.InvalidArgument, "query_vector must not be empty")
	}
	if wantDims := s.db.Indexer().Vectors().ExpectedDims(); wantDims > 0 && len(req.QueryVector) != wantDims {
		return nil, status.Errorf(codes.InvalidArgument, "query_vector dimension mismatch: got=%d want=%d", len(req.QueryVector), wantDims)
	}
	if err := checkVector("query_vector", req.QueryVector); err != nil {
		return nil, err
	}
	if req.K > MaxSearchK {
		return nil, status.Errorf(codes.InvalidArgument, "k %d exceeds max supported %d", req.K, MaxSearchK)
	}
	validAt := req.ValidAt
	if validAt == 0 {
		validAt = time.Now().Unix()
	}

	if req.ExpandDepth > engine.MaxGraphExpandDepth {
		return nil, status.Errorf(codes.InvalidArgument, "expand_depth %d exceeds max supported %d", req.ExpandDepth, engine.MaxGraphExpandDepth)
	}
	if err := s.settle(req.AsOf); err != nil {
		return nil, err
	}
	tags := make([]uint32, 0, len(req.Tags))
	known := true
	for _, t := range req.Tags {
		if err := attribute.CheckTagKey(t.GetKey()); err != nil {
			return nil, dictionaryError(err)
		}
		id, ok := s.db.Registry().TagID(attribute.Tag{Key: t.GetKey(), Value: t.GetValue()})
		known = known && ok
		tags = append(tags, id)
	}
	if !known {
		return &chronodbv1.SearchResponse{}, nil // no edge has ever carried one of them
	}

	res, err := s.db.Executor().ExecuteSearch(req.QueryVector, engine.QueryOptions{
		K:       int(req.K),
		ValidAt: validAt,
		AsOf:    req.GetAsOf(),
		Tags:    distinct(tags),
	})
	if errors.Is(err, index.ErrFutureAsOf) {
		return nil, status.Error(codes.InvalidArgument, err.Error())
	}
	if err != nil {
		return nil, err
	}

	out := make([]*chronodbv1.SearchResult, 0, len(res.Hits))
	var ends []uint64
	for _, h := range res.Hits {
		if !withoutEndpoints(h.Edge) {
			ends = append(ends, h.Edge.Source, h.Edge.Target)
		}
		out = append(out, &chronodbv1.SearchResult{
			Id:        h.Edge.ID,
			Distance:  h.Distance,
			Payload:   append([]byte(nil), h.Edge.Payload...),
			ValidFrom: h.Edge.ValidFrom,
			ValidTo:   h.Edge.ValidTo,
			CommitT:   h.Edge.CommitT,
			Relation:  s.db.Registry().RelationName(h.Edge.Relation),
			FromNode:  h.Edge.Source,
			ToNode:    h.Edge.Target,
			Tags:      s.tagsToProto(h.Edge.AttrIDs),
		})
	}
	resp := &chronodbv1.SearchResponse{Results: out}
	if req.ExpandDepth > 0 && len(ends) > 0 {
		resp.Expanded, resp.ExpandedTruncated, err = s.walk(ctx, req.GetAsOf(), graph.WalkOptions{
			Start:   ends,
			Depth:   int(req.ExpandDepth),
			ValidAt: validAt,
		}, defaultTraverseLimit, maxWalkBytes-proto.Size(resp), s.edgeToProtoNoVector)
		if err != nil {
			return nil, err
		}
	}
	return resp, nil
}

// Traverse walks the property graph breadth first.
func (s *Service) Traverse(ctx context.Context, req *chronodbv1.TraverseRequest) (*chronodbv1.TraverseResponse, error) {
	switch {
	case len(req.GetStartNodes()) == 0 || slices.Contains(req.GetStartNodes(), 0):
		return nil, status.Error(codes.InvalidArgument, "start_nodes must hold at least one node id, and no zeros")
	case len(req.StartNodes) > MaxTraverseStarts:
		return nil, status.Errorf(codes.InvalidArgument, "%d start_nodes exceed max supported %d", len(req.StartNodes), MaxTraverseStarts)
	case req.Depth > MaxTraverseDepth:
		return nil, status.Errorf(codes.InvalidArgument, "depth %d exceeds max supported %d", req.Depth, MaxTraverseDepth)
	case req.Limit > MaxTraverseLimit:
		return nil, status.Errorf(codes.InvalidArgument, "limit %d exceeds max supported %d", req.Limit, MaxTraverseLimit)
	case req.AsOf < 0:
		return nil, status.Error(codes.InvalidArgument, "as_of must not be negative")
	}
	if err := s.settle(req.AsOf); err != nil {
		return nil, err
	}
	o := graph.WalkOptions{Start: req.StartNodes, Depth: max(int(req.Depth), 1), ValidAt: req.ValidAt}
	if o.ValidAt == 0 {
		o.ValidAt = time.Now().Unix()
	}
	switch req.Direction {
	case chronodbv1.Direction_DIRECTION_OUT:
		o.Direction = graph.Outgoing
	case chronodbv1.Direction_DIRECTION_IN:
		o.Direction = graph.Incoming
	case chronodbv1.Direction_DIRECTION_BOTH:
		o.Direction = graph.Both
	default:
		return nil, status.Errorf(codes.InvalidArgument, "unknown direction %d", req.Direction)
	}
	for _, name := range req.Relations {
		if name == "" {
			return nil, status.Error(codes.InvalidArgument, "relations must not contain an empty name")
		}
		if id, ok := s.db.Registry().RelationID(name); ok && id != 0 {
			o.Relations = append(o.Relations, id)
		}
	}
	if len(req.Relations) > 0 && len(o.Relations) == 0 {
		return &chronodbv1.TraverseResponse{}, nil // no edge has any of them
	}
	limit := int(req.Limit)
	if limit == 0 {
		limit = defaultTraverseLimit
	}
	convert := s.edgeToProtoNoVector
	if req.IncludeVectors {
		convert = s.edgeToProto
	}
	edges, truncated, err := s.walk(ctx, req.AsOf, o, limit, maxWalkBytes, convert)
	if err != nil {
		return nil, err
	}
	return &chronodbv1.TraverseResponse{Edges: edges, Truncated: truncated}, nil
}

// settle rejects an as_of in the future and waits until the state at as_of is final.
func (s *Service) settle(asOf int64) error {
	if asOf == 0 {
		return nil
	}
	if err := s.db.Indexer().Settle(asOf); err != nil {
		return edgeError("as_of", err)
	}
	return nil
}

// withoutEndpoints reports whether e was stored without from_node and to_node. Such an edge points
// from its own ID to itself, which says nothing about the node that happens to have that number.
func withoutEndpoints(e *core.Edge) bool { return e.Source == e.ID && e.Target == e.ID }

// walk collects up to limit edges, and about maxBytes of them, from a graph walk. It skips edges
// that were stored without endpoints.
func (s *Service) walk(ctx context.Context, asOf int64, o graph.WalkOptions, limit, maxBytes int, convert func(*core.Edge) *chronodbv1.Edge) (out []*chronodbv1.TraversedEdge, truncated bool, err error) {
	err = s.db.Executor().Walk(ctx, asOf, o, func(e *core.Edge, hop int) (bool, error) {
		if withoutEndpoints(e) {
			return true, nil
		}
		te := &chronodbv1.TraversedEdge{Edge: convert(e), Hop: uint32(hop)}
		maxBytes -= proto.Size(te) + 8 // framing
		if len(out) == limit || maxBytes < 0 {
			truncated = true
			return false, nil
		}
		out = append(out, te)
		return true, nil
	})
	if ctx.Err() != nil {
		return nil, false, status.FromContextError(ctx.Err()).Err()
	}
	if err != nil {
		return nil, false, edgeError("walk graph", err)
	}
	return out, truncated, nil
}

// distinct returns the sorted IDs without repeats, or nil if there are none.
func distinct(ids []uint32) []uint32 {
	return slices.Compact(slices.Sorted(slices.Values(ids)))
}

func (s *Service) Delete(ctx context.Context, req *chronodbv1.DeleteRequest) (*chronodbv1.DeleteResponse, error) {
	_ = ctx
	if req == nil || len(req.Ids) == 0 {
		return &chronodbv1.DeleteResponse{}, nil
	}

	var deleted uint32
	for _, id := range req.Ids {
		if req.GetKeepHistory() {
			ok, err := s.db.Indexer().RetractEdge(id)
			if err != nil {
				return nil, status.Errorf(codes.Internal, "retract edge %d: %v", id, err)
			}
			if ok {
				deleted++ // the ID stays taken: its history is still readable
			}
			continue
		}
		ok, err := s.db.Executor().DeleteEdge(id)
		if err != nil {
			return nil, status.Errorf(codes.Internal, "delete edge %d: %v", id, err)
		}
		if ok {
			s.db.ReleaseEdgeID(id)
			deleted++
		}
	}
	return &chronodbv1.DeleteResponse{Deleted: deleted}, nil
}

func (s *Service) GetEdge(ctx context.Context, req *chronodbv1.GetEdgeRequest) (*chronodbv1.GetEdgeResponse, error) {
	_ = ctx
	if req == nil || req.Id == 0 {
		return nil, status.Error(codes.InvalidArgument, "id is required")
	}
	if req.AsOf < 0 {
		return nil, status.Error(codes.InvalidArgument, "as_of must not be negative")
	}
	e, err := s.db.Executor().GetEdge(req.Id, req.AsOf)
	if err != nil {
		return nil, edgeError("get edge", err)
	}
	if req.ValidAt > 0 && !e.IsValidAt(req.ValidAt) {
		return nil, status.Error(codes.NotFound, "edge not valid at requested timestamp")
	}
	return &chronodbv1.GetEdgeResponse{Edge: s.edgeToProto(e)}, nil
}

func (s *Service) ListEdges(ctx context.Context, req *chronodbv1.ListEdgesRequest) (*chronodbv1.ListEdgesResponse, error) {
	_ = ctx
	if req == nil {
		req = &chronodbv1.ListEdgesRequest{}
	}
	var (
		out    []*chronodbv1.Edge
		seen   uint64
		limit  = int(req.GetLimit())
		offset = req.GetOffset()
	)
	if limit <= 0 {
		limit = 100
	}
	if limit > 5000 {
		limit = 5000
	}
	validAt := req.GetValidAt()
	var matchedOffset uint64
	if req.GetAsOf() < 0 {
		return nil, status.Error(codes.InvalidArgument, "as_of must not be negative")
	}
	err := s.db.Executor().StreamEdges(req.GetAsOf(), func(e *core.Edge) error {
		if validAt > 0 && !e.IsValidAt(validAt) {
			return nil
		}
		if matchedOffset < offset {
			matchedOffset++
			return nil
		}
		seen++
		out = append(out, s.edgeToProto(e))
		if len(out) >= limit {
			return io.EOF
		}
		return nil
	})
	if err != nil && !errors.Is(err, io.EOF) {
		return nil, edgeError("list edges", err)
	}
	return &chronodbv1.ListEdgesResponse{
		Edges:      out,
		NextOffset: offset + seen,
	}, nil
}

func (s *Service) CloseEdge(ctx context.Context, req *chronodbv1.CloseEdgeRequest) (*chronodbv1.CloseEdgeResponse, error) {
	_ = ctx
	if req == nil || req.Id == 0 {
		return nil, status.Error(codes.InvalidArgument, "id is required")
	}
	validTo := req.GetValidTo()
	if validTo == 0 {
		validTo = time.Now().Unix()
	}
	if err := s.db.Indexer().CloseEdge(req.Id, validTo); err != nil {
		return nil, edgeError("close edge", err)
	}
	return &chronodbv1.CloseEdgeResponse{Closed: true}, nil
}

// SupersedeEdge closes an edge and opens its replacement in one atomic write.
func (s *Service) SupersedeEdge(ctx context.Context, req *chronodbv1.SupersedeEdgeRequest) (*chronodbv1.SupersedeEdgeResponse, error) {
	_ = ctx
	if req.GetId() == 0 {
		return nil, status.Error(codes.InvalidArgument, "id is required")
	}
	in := req.GetSuccessor()
	if len(in.GetVector()) == 0 {
		return nil, status.Error(codes.InvalidArgument, "successor vector must not be empty")
	}
	if in.Id != 0 || in.ValidFrom != 0 {
		return nil, status.Error(codes.InvalidArgument, "successor id and valid_from are assigned by the server")
	}
	if want := s.db.Indexer().Vectors().ExpectedDims(); want > 0 && len(in.Vector) != want {
		return nil, status.Errorf(codes.InvalidArgument, "successor vector dimension mismatch: got=%d want=%d", len(in.Vector), want)
	}
	if err := checkVector("successor vector", in.Vector); err != nil {
		return nil, err
	}
	at := req.GetAt()
	if at == 0 {
		at = time.Now().Unix()
	}
	relation, err := s.db.Registry().InternRelation(in.Relation)
	if err != nil {
		return nil, dictionaryError(err)
	}
	tags, err := s.internTags([][]*chronodbv1.Tag{in.Tags})
	if err != nil {
		return nil, err
	}
	id := s.db.NextEdgeID()
	if id == 0 {
		return nil, status.Error(codes.ResourceExhausted, "edge id space exhausted")
	}
	next, err := s.db.Indexer().Supersede(req.Id, at, func(old *core.Edge) *core.Edge {
		e := &core.Edge{
			ID:       id,
			Source:   old.Source,
			Target:   old.Target,
			Relation: old.Relation,
			AttrIDs:  old.AttrIDs,
			ValidTo:  in.ValidTo,
			Payload:  append([]byte(nil), in.Payload...),
		}
		if in.FromNode != 0 {
			e.Source = in.FromNode
		}
		if in.ToNode != 0 {
			e.Target = in.ToNode
		}
		if in.Relation != "" {
			e.Relation = relation
		}
		if len(in.Tags) > 0 {
			e.AttrIDs = tags[0]
		}
		s.db.Indexer().Vectors().SetVector(e, in.Vector)
		return e
	})
	if next == nil {
		s.db.ReleaseEdgeID(id) // nothing was stored
	}
	if err != nil {
		return nil, edgeError("supersede edge", err)
	}
	return &chronodbv1.SupersedeEdgeResponse{Id: next.ID, CommitT: next.CommitT}, nil
}

// edgeError maps an engine error to the gRPC status a client can act on.
func edgeError(op string, err error) error {
	switch {
	case errors.Is(err, badger.ErrEdgeNotFound):
		return status.Error(codes.NotFound, "edge not found")
	case errors.Is(err, index.ErrInvalidInterval), errors.Is(err, index.ErrFutureAsOf):
		return status.Error(codes.InvalidArgument, err.Error())
	default:
		return status.Errorf(codes.Internal, "%s: %v", op, err)
	}
}

// Version is what Health reports. Release builds set it with the linker, see the Dockerfile.
var Version = "dev"

func (s *Service) Health(ctx context.Context, req *chronodbv1.HealthRequest) (*chronodbv1.HealthResponse, error) {
	_ = ctx
	_ = req
	return &chronodbv1.HealthResponse{
		Status:        "ok",
		UptimeSeconds: float32(time.Since(s.startedAt).Seconds()),
		Version:       Version,
	}, nil
}

func (s *Service) Login(ctx context.Context, req *chronodbv1.LoginRequest) (*chronodbv1.LoginResponse, error) {
	if req == nil {
		return nil, status.Error(codes.InvalidArgument, "request is nil")
	}
	if err := s.allowLogin(clientKey(ctx)); err != nil {
		return nil, err
	}
	if expected := strings.TrimSpace(os.Getenv("CHRONODB_PASSWORD")); expected != "" {
		if !subtleConstantTimeEq(req.GetPassword(), expected) {
			return nil, status.Error(codes.Unauthenticated, "invalid username or password")
		}
	}
	user := strings.TrimSpace(req.GetUsername())
	if user == "" {
		user = "anonymous"
	}
	tok, err := newSessionToken()
	if err != nil {
		return nil, status.Errorf(codes.Internal, "issue session token: %v", err)
	}
	exp := time.Now().Add(sessionTTL).Unix()
	s.mu.Lock()
	s.purgeExpiredSessionsLocked(time.Now().Unix())
	if len(s.sessions) >= maxSessions {
		s.mu.Unlock()
		return nil, status.Error(codes.ResourceExhausted, "too many active sessions")
	}
	s.sessions[tok] = sessionState{Username: user, ExpiresAt: exp}
	s.mu.Unlock()
	return &chronodbv1.LoginResponse{
		SessionToken:  tok,
		ExpiresAtUnix: exp,
		Username:      user,
	}, nil
}

func clientKey(ctx context.Context) string {
	if p, ok := peer.FromContext(ctx); ok && p.Addr != nil {
		return p.Addr.String()
	}
	return "unknown"
}

func (s *Service) allowLogin(key string) error {
	now := time.Now()
	s.loginMu.Lock()
	defer s.loginMu.Unlock()
	cut := now.Add(-loginRateWindow)
	hits := s.loginHits[key]
	kept := hits[:0]
	for _, t := range hits {
		if t.After(cut) {
			kept = append(kept, t)
		}
	}
	if len(kept) >= loginRateMax {
		s.loginHits[key] = kept
		return status.Error(codes.ResourceExhausted, "login rate limit exceeded")
	}
	s.loginHits[key] = append(kept, now)
	return nil
}

func (s *Service) purgeExpiredSessionsLocked(nowUnix int64) {
	for tok, st := range s.sessions {
		if st.ExpiresAt <= nowUnix {
			delete(s.sessions, tok)
		}
	}
}

func subtleConstantTimeEq(a, b string) bool {
	if len(a) != len(b) {
		// Compare against itself to keep timing closer when lengths differ.
		return false
	}
	var v byte
	for i := 0; i < len(a); i++ {
		v |= a[i] ^ b[i]
	}
	return v == 0
}

func (s *Service) WhoAmI(ctx context.Context, req *chronodbv1.WhoAmIRequest) (*chronodbv1.WhoAmIResponse, error) {
	_ = ctx
	if req == nil {
		return &chronodbv1.WhoAmIResponse{Authenticated: false}, nil
	}
	st, ok := s.sessionForToken(strings.TrimSpace(req.GetSessionToken()))
	if !ok {
		return &chronodbv1.WhoAmIResponse{Authenticated: false}, nil
	}
	return &chronodbv1.WhoAmIResponse{
		Authenticated: true,
		Username:      st.Username,
		ExpiresAtUnix: st.ExpiresAt,
	}, nil
}

func (s *Service) Logout(ctx context.Context, req *chronodbv1.LogoutRequest) (*chronodbv1.LogoutResponse, error) {
	_ = ctx
	if req == nil {
		return &chronodbv1.LogoutResponse{Ok: true}, nil
	}
	tok := strings.TrimSpace(req.GetSessionToken())
	if tok != "" {
		s.mu.Lock()
		delete(s.sessions, tok)
		s.mu.Unlock()
	}
	return &chronodbv1.LogoutResponse{Ok: true}, nil
}

func (s *Service) SetConnectionSettings(ctx context.Context, req *chronodbv1.SetConnectionSettingsRequest) (*chronodbv1.SetConnectionSettingsResponse, error) {
	_ = ctx
	if req == nil || req.Settings == nil {
		return nil, status.Error(codes.InvalidArgument, "settings are required")
	}
	if _, ok := s.sessionForToken(strings.TrimSpace(req.GetSessionToken())); !ok {
		return nil, status.Error(codes.Unauthenticated, "valid session_token required")
	}
	endpoint := strings.TrimSpace(req.Settings.GetGrpcEndpoint())
	if endpoint == "" {
		return nil, status.Error(codes.InvalidArgument, "grpc_endpoint is required")
	}
	next := &chronodbv1.ConnectionSettings{
		GrpcEndpoint:   endpoint,
		UseTls:         req.Settings.GetUseTls(),
		ConnectionName: strings.TrimSpace(req.Settings.GetConnectionName()),
	}
	s.mu.Lock()
	s.settings = next
	s.mu.Unlock()
	return &chronodbv1.SetConnectionSettingsResponse{Settings: next}, nil
}

func (s *Service) GetConnectionSettings(ctx context.Context, req *chronodbv1.GetConnectionSettingsRequest) (*chronodbv1.GetConnectionSettingsResponse, error) {
	_ = ctx
	if req == nil {
		return nil, status.Error(codes.InvalidArgument, "request is nil")
	}
	if _, ok := s.sessionForToken(strings.TrimSpace(req.GetSessionToken())); !ok {
		return nil, status.Error(codes.Unauthenticated, "valid session_token required")
	}
	s.mu.RLock()
	cur := proto.Clone(s.settings).(*chronodbv1.ConnectionSettings)
	s.mu.RUnlock()
	return &chronodbv1.GetConnectionSettingsResponse{Settings: cur}, nil
}

func (s *Service) ExportSnapshot(req *chronodbv1.ExportSnapshotRequest, stream chronodbv1.ChronoDBService_ExportSnapshotServer) error {
	if req == nil {
		return status.Error(codes.InvalidArgument, "request is nil")
	}
	dst, err := s.snapshotPath(strings.TrimSpace(req.GetDestinationPath()))
	if err != nil {
		return status.Error(codes.InvalidArgument, err.Error())
	}
	if dst == "" {
		return status.Error(codes.InvalidArgument, "destination_path is required")
	}
	if err := stream.Send(&chronodbv1.ExportProgress{
		Status: "started",
	}); err != nil {
		return err
	}
	snapshotID, size, err := s.db.ExportVectorSnapshot(dst)
	if err != nil {
		switch {
		case errors.Is(err, engine.ErrExportDestinationEmpty):
			return status.Error(codes.InvalidArgument, err.Error())
		case errors.Is(err, engine.ErrExportDestinationIsDir):
			return status.Error(codes.InvalidArgument, err.Error())
		default:
			return status.Errorf(codes.Internal, "export snapshot: %v", err)
		}
	}
	return stream.Send(&chronodbv1.ExportProgress{
		SnapshotId:   snapshotID,
		BytesWritten: size,
		TotalBytes:   size,
		Status:       "completed",
	})
}

func (s *Service) GetHistory(ctx context.Context, req *chronodbv1.GetHistoryRequest) (*chronodbv1.GetHistoryResponse, error) {
	_ = ctx
	if req == nil || req.Id == 0 {
		return nil, status.Error(codes.InvalidArgument, "id is required")
	}
	versions, err := s.db.Store().History(req.Id)
	if err != nil {
		return nil, edgeError("get history", err)
	}
	out := make([]*chronodbv1.Edge, len(versions))
	for i, v := range versions {
		out[i] = s.edgeToProto(v.Edge)
		out[i].SupersededT = v.SupersededT
	}
	return &chronodbv1.GetHistoryResponse{Versions: out}, nil
}

func (s *Service) GetNeighbors(ctx context.Context, req *chronodbv1.GetNeighborsRequest) (*chronodbv1.GetNeighborsResponse, error) {
	_ = ctx
	if req == nil || req.Id == 0 {
		return nil, status.Error(codes.InvalidArgument, "id is required")
	}
	maxHops := int(req.GetDepth())
	if maxHops <= 0 {
		maxHops = 1
	}
	if maxHops > 32 {
		maxHops = 32
	}
	ids, links, err := s.db.Indexer().Vectors().NeighborhoodSubgraph(req.Id, maxHops)
	if err != nil {
		if errors.Is(err, hnsw.ErrNeighborNotIndexed) {
			return nil, status.Error(codes.NotFound, "id not in vector index")
		}
		return nil, status.Errorf(codes.Internal, "neighborhood: %v", err)
	}
	if len(ids) > MaxNeighborNodes {
		return nil, status.Errorf(codes.ResourceExhausted, "neighborhood has %d nodes; max %d (reduce depth)", len(ids), MaxNeighborNodes)
	}
	nodes := make([]*chronodbv1.Edge, 0, len(ids))
	for _, id := range ids {
		e, err := s.db.Store().GetEdge(id)
		if err != nil {
			if errors.Is(err, badger.ErrEdgeNotFound) {
				continue
			}
			return nil, err
		}
		nodes = append(nodes, s.edgeToProto(e))
	}
	outLinks := make([]*chronodbv1.GraphEdge, 0, len(links))
	for _, L := range links {
		outLinks = append(outLinks, &chronodbv1.GraphEdge{
			Source: L.Src,
			Target: L.Tgt,
			Weight: L.Weight,
		})
	}
	return &chronodbv1.GetNeighborsResponse{Nodes: nodes, Links: outLinks}, nil
}

func (s *Service) CompareSnapshots(ctx context.Context, req *chronodbv1.CompareSnapshotsRequest) (*chronodbv1.CompareSnapshotsResponse, error) {
	_ = ctx
	if req == nil {
		return nil, status.Error(codes.InvalidArgument, "request is nil")
	}
	left, err := s.snapshotPath(strings.TrimSpace(req.GetLeftPath()))
	if err != nil {
		return nil, status.Error(codes.InvalidArgument, err.Error())
	}
	right, err := s.snapshotPath(strings.TrimSpace(req.GetRightPath()))
	if err != nil {
		return nil, status.Error(codes.InvalidArgument, err.Error())
	}
	lb, err := os.ReadFile(left)
	if err != nil {
		return nil, status.Errorf(codes.Internal, "read left snapshot: %v", err)
	}
	rb, err := os.ReadFile(right)
	if err != nil {
		return nil, status.Errorf(codes.Internal, "read right snapshot: %v", err)
	}
	lh := sha256.Sum256(lb)
	rh := sha256.Sum256(rb)
	return &chronodbv1.CompareSnapshotsResponse{
		LeftSizeBytes:  uint64(len(lb)),
		RightSizeBytes: uint64(len(rb)),
		SizeDeltaBytes: int64(len(rb) - len(lb)),
		Equal:          lh == rh,
	}, nil
}

func (s *Service) StreamProjection(req *chronodbv1.StreamProjectionRequest, stream chronodbv1.ChronoDBService_StreamProjectionServer) error {
	if req == nil {
		return status.Error(codes.InvalidArgument, "request is nil")
	}
	validAt := req.GetValidAt()
	maxPoints := int(req.GetMaxPoints())
	if maxPoints <= 0 {
		maxPoints = 5000
	}
	batchSize := int(req.GetBatchSize())
	if batchSize <= 0 {
		batchSize = 256
	}
	points := make([]*chronodbv1.ProjectionPoint, 0, batchSize)
	sent := 0
	err := s.db.Store().StreamEdgesByPrefix(badger.PrefixEdge, 0, func(e *core.Edge) error {
		if sent >= maxPoints {
			return io.EOF
		}
		if validAt > 0 && !e.IsValidAt(validAt) {
			return nil
		}
		v := e.VectorFloat
		if len(v) == 0 && len(e.Vector) > 0 {
			v = vector.DequantizeSQ8(e.Vector)
		}
		if len(v) == 0 {
			return nil
		}
		p := &chronodbv1.ProjectionPoint{
			Id:    e.ID,
			X:     v[0],
			Y:     0,
			Label: s.db.Registry().RelationName(e.Relation),
		}
		if len(v) > 1 {
			p.Y = v[1]
		}
		points = append(points, p)
		sent++
		if len(points) >= batchSize {
			if err := stream.Send(&chronodbv1.ProjectionBatch{Points: points}); err != nil {
				return err
			}
			points = make([]*chronodbv1.ProjectionPoint, 0, batchSize)
		}
		return nil
	})
	if err != nil && !errors.Is(err, io.EOF) {
		return status.Errorf(codes.Internal, "stream projection: %v", err)
	}
	if len(points) > 0 {
		if err := stream.Send(&chronodbv1.ProjectionBatch{Points: points}); err != nil {
			return err
		}
	}
	return stream.Send(&chronodbv1.ProjectionBatch{Done: true})
}

func (s *Service) RestoreSnapshot(req *chronodbv1.RestoreSnapshotRequest, stream chronodbv1.ChronoDBService_RestoreSnapshotServer) error {
	if req == nil {
		return status.Error(codes.InvalidArgument, "request is nil")
	}
	src, err := s.snapshotPath(strings.TrimSpace(req.GetSourcePath()))
	if err != nil {
		return status.Error(codes.InvalidArgument, err.Error())
	}
	if src == "" {
		return status.Error(codes.InvalidArgument, "source_path is required")
	}
	if err := stream.Send(&chronodbv1.RestoreProgress{Status: "started"}); err != nil {
		return err
	}
	f, err := os.Open(src)
	if err != nil {
		return status.Errorf(codes.Internal, "open snapshot: %v", err)
	}
	defer func() { _ = f.Close() }() // read-only
	if err := s.db.RestoreVectorSnapshot(f); errors.Is(err, hnsw.ErrSnapshotFormat) {
		return status.Errorf(codes.InvalidArgument, "restore snapshot: %v", err)
	} else if err != nil {
		return status.Errorf(codes.Internal, "restore snapshot: %v", err)
	}
	return stream.Send(&chronodbv1.RestoreProgress{
		Status:      "completed",
		NodesLoaded: uint64(s.db.Indexer().Vectors().VectorNodeCount()),
	})
}

func (s *Service) snapshotPath(raw string) (string, error) {
	if raw == "" {
		return "", errors.New("snapshot path is required")
	}
	base := filepath.Join(s.db.DataDir(), "snapshots")
	clean := filepath.Clean(raw)
	if !filepath.IsAbs(clean) {
		clean = filepath.Join(base, clean)
	}
	abs, err := filepath.Abs(clean)
	if err != nil {
		return "", fmt.Errorf("invalid path: %w", err)
	}
	baseAbs, err := filepath.Abs(base)
	if err != nil {
		return "", fmt.Errorf("invalid snapshot base path: %w", err)
	}
	if abs != baseAbs && !strings.HasPrefix(abs, baseAbs+string(os.PathSeparator)) {
		return "", fmt.Errorf("snapshot path %q is outside allowed directory %q", abs, baseAbs)
	}
	return abs, nil
}

func (s *Service) RunBenchmark(req *chronodbv1.RunBenchmarkRequest, stream chronodbv1.ChronoDBService_RunBenchmarkServer) error {
	if req == nil {
		return status.Error(codes.InvalidArgument, "request is nil")
	}
	if err := stream.Send(&chronodbv1.BenchmarkProgress{
		Stage:   "prepare",
		Message: "collecting query vectors",
	}); err != nil {
		return err
	}
	queryCount := int(req.GetQueryCount())
	if queryCount <= 0 {
		queryCount = 100
	}
	queries := make([][]float32, 0, queryCount)
	_ = s.db.Store().StreamEdgesByPrefix(badger.PrefixEdge, 0, func(e *core.Edge) error {
		if len(queries) >= queryCount {
			return io.EOF
		}
		if len(e.VectorFloat) > 0 {
			queries = append(queries, append([]float32(nil), e.VectorFloat...))
		} else if len(e.Vector) > 0 {
			queries = append(queries, vector.DequantizeSQ8(e.Vector))
		}
		return nil
	})
	if len(queries) == 0 {
		return stream.Send(&chronodbv1.BenchmarkProgress{
			Stage:   "done",
			Message: "no vectors to benchmark",
			Done:    true,
		})
	}
	k := int(req.GetK())
	if k <= 0 {
		k = 10
	}
	start := time.Now()
	var totalLatency time.Duration
	for _, q := range queries {
		t0 := time.Now()
		_, err := s.db.Executor().ExecuteSearch(q, engine.QueryOptions{
			K:       k,
			ValidAt: time.Now().Unix(),
		})
		if err != nil {
			return status.Errorf(codes.Internal, "benchmark search: %v", err)
		}
		totalLatency += time.Since(t0)
	}
	wall := time.Since(start)
	secs := wall.Seconds()
	if secs <= 0 {
		secs = 1e-9
	}
	qps := float32(float64(len(queries)) / secs)
	meanMs := float32(totalLatency.Microseconds()) / 1000.0 / float32(len(queries))
	return stream.Send(&chronodbv1.BenchmarkProgress{
		Stage:         "done",
		Message:       "benchmark completed",
		Qps:           qps,
		MeanLatencyMs: meanMs,
		RecallAt_10:   0,
		Done:          true,
	})
}

func (s *Service) GetStats(ctx context.Context, req *chronodbv1.GetStatsRequest) (*chronodbv1.GetStatsResponse, error) {
	_ = ctx
	_ = req
	disk, err := s.db.DiskUsageBytes()
	if err != nil {
		return nil, status.Errorf(codes.Internal, "disk usage: %v", err)
	}
	hist, err := s.db.Store().RelationHistogram()
	if err != nil {
		return nil, status.Errorf(codes.Internal, "relation histogram: %v", err)
	}
	rel := make(map[string]uint64, len(hist))
	for k, v := range hist {
		rel[s.db.Registry().RelationName(k)] = v
	}
	var layers uint32
	if g := s.db.Indexer().Vectors().Graph(); g != nil {
		layers = uint32(g.LayerCount())
	}
	if fg := s.db.Indexer().Vectors().FloatGraph(); fg != nil {
		if lc := uint32(fg.LayerCount()); lc > layers {
			layers = lc
		}
	}
	uptime := float32(time.Since(s.startedAt).Seconds())
	return &chronodbv1.GetStatsResponse{
		TotalVectors:         uint64(s.db.Indexer().Vectors().VectorNodeCount()),
		HnswLayers:           layers,
		DiskUsageBytes:       disk,
		UptimeSeconds:        uptime,
		RelationDistribution: rel,
	}, nil
}
