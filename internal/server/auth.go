package server

import (
	"context"
	"os"
	"strings"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"
)

const (
	mdSessionToken  = "session-token"
	mdAuthorization = "authorization"
)

// AuthRequired reports whether CHRONODB_PASSWORD is set (production auth mode).
func AuthRequired() bool {
	return strings.TrimSpace(os.Getenv("CHRONODB_PASSWORD")) != ""
}

func tokenFromContext(ctx context.Context) string {
	md, ok := metadata.FromIncomingContext(ctx)
	if !ok {
		return ""
	}
	if vals := md.Get(mdSessionToken); len(vals) > 0 {
		return strings.TrimSpace(vals[0])
	}
	for _, v := range md.Get(mdAuthorization) {
		v = strings.TrimSpace(v)
		if len(v) >= 7 && strings.EqualFold(v[:7], "bearer ") {
			return strings.TrimSpace(v[7:])
		}
	}
	return ""
}

func isPublicMethod(fullMethod string) bool {
	switch {
	case strings.HasSuffix(fullMethod, "/Health"),
		strings.HasSuffix(fullMethod, "/Login"):
		return true
	default:
		return false
	}
}

func (s *Service) requireAuth(ctx context.Context, fullMethod string) error {
	if !AuthRequired() || isPublicMethod(fullMethod) {
		return nil
	}
	tok := tokenFromContext(ctx)
	if tok == "" {
		return status.Error(codes.Unauthenticated, "session token required (metadata session-token or Authorization: Bearer)")
	}
	if _, ok := s.sessionForToken(tok); !ok {
		return status.Error(codes.Unauthenticated, "invalid or expired session token")
	}
	return nil
}

// UnaryAuthInterceptor enforces session auth when CHRONODB_PASSWORD is set.
func (s *Service) UnaryAuthInterceptor(ctx context.Context, req any, info *grpc.UnaryServerInfo, handler grpc.UnaryHandler) (any, error) {
	if err := s.requireAuth(ctx, info.FullMethod); err != nil {
		return nil, err
	}
	return handler(ctx, req)
}

type authStream struct {
	grpc.ServerStream
	ctx context.Context
}

func (s *authStream) Context() context.Context { return s.ctx }

// StreamAuthInterceptor enforces session auth on streaming RPCs when password auth is enabled.
func (s *Service) StreamAuthInterceptor(srv any, ss grpc.ServerStream, info *grpc.StreamServerInfo, handler grpc.StreamHandler) error {
	if err := s.requireAuth(ss.Context(), info.FullMethod); err != nil {
		return err
	}
	return handler(srv, &authStream{ServerStream: ss, ctx: ss.Context()})
}
