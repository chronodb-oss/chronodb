package main

import (
	"context"
	"crypto/tls"
	"flag"
	"log"
	"net"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	chronodbv1 "github.com/chronodb-oss/chronodb/gen/go/chronodb/v1"
	"github.com/chronodb-oss/chronodb/internal/engine"
	"github.com/chronodb-oss/chronodb/internal/index/vector"
	"github.com/chronodb-oss/chronodb/internal/server"
	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials"
)

const shutdownTimeout = 30 * time.Second

func main() {
	dir := flag.String("db", "./chronodb-data", "Badger data directory")
	addr := flag.String("addr", "127.0.0.1:50051", "gRPC listen address")
	vectorType := flag.String("vector-type", "", "how vectors are stored: sq8 (1 byte per number) or float32 (exact, 4 bytes); cannot change once the database holds vectors (default: what the database already uses, sq8 if new)")
	allowInsecure := flag.Bool("allow-insecure", false, "allow non-loopback bind without CHRONODB_PASSWORD (also CHRONODB_ALLOW_INSECURE=1)")
	tlsCert := flag.String("tls-cert", "", "TLS certificate file (enables TLS when set with -tls-key)")
	tlsKey := flag.String("tls-key", "", "TLS private key file")
	flag.Parse()

	if envTruthy(os.Getenv("CHRONODB_ALLOW_INSECURE")) {
		*allowInsecure = true
	}

	if err := server.CheckBindAuth(*addr, *allowInsecure); err != nil {
		log.Fatalf("chronod: %v", err)
	}
	if !server.IsLoopbackHost(bindHost(*addr)) && *allowInsecure && !server.AuthRequired() {
		log.Printf("chronod: WARNING non-loopback bind %q without CHRONODB_PASSWORD (--allow-insecure)", *addr)
	}

	db, err := openDB(*dir, *vectorType)
	if err != nil {
		log.Fatalf("open: %v", err)
	}

	lis, err := net.Listen("tcp", *addr)
	if err != nil {
		log.Fatalf("listen %s: %v", *addr, err)
	}
	svc := server.New(db)
	opts := []grpc.ServerOption{
		grpc.MaxRecvMsgSize(8 << 20), // 8 MiB
		grpc.MaxSendMsgSize(8 << 20),
		grpc.UnaryInterceptor(svc.UnaryAuthInterceptor),
		grpc.StreamInterceptor(svc.StreamAuthInterceptor),
	}
	if *tlsCert != "" || *tlsKey != "" {
		if *tlsCert == "" || *tlsKey == "" {
			log.Fatal("chronod: both -tls-cert and -tls-key are required for TLS")
		}
		cert, err := tls.LoadX509KeyPair(*tlsCert, *tlsKey)
		if err != nil {
			log.Fatalf("tls: %v", err)
		}
		opts = append(opts, grpc.Creds(credentials.NewServerTLSFromCert(&cert)))
	}
	grpcServer := grpc.NewServer(opts...)
	chronodbv1.RegisterChronoDBServiceServer(grpcServer, svc)

	nVec := db.Indexer().Vectors().VectorNodeCount()
	authMode := "open"
	if server.AuthRequired() {
		authMode = "password"
	}
	tlsMode := "off"
	if *tlsCert != "" {
		tlsMode = "on"
	}
	log.Printf("chronod: ready db=%q addr=%q vector_type=%s vector_nodes=%d auth=%s tls=%s", *dir, *addr, db.VectorType(), nVec, authMode, tlsMode)

	go func() {
		if err := grpcServer.Serve(lis); err != nil {
			log.Printf("grpc serve: %v", err)
		}
	}()

	sig := make(chan os.Signal, 1)
	signal.Notify(sig, syscall.SIGINT, syscall.SIGTERM)
	<-sig

	stopped := make(chan struct{})
	go func() {
		grpcServer.GracefulStop()
		close(stopped)
	}()
	select {
	case <-stopped:
	case <-time.After(shutdownTimeout):
		log.Printf("chronod: graceful stop exceeded %s; forcing stop", shutdownTimeout)
		grpcServer.Stop()
		<-stopped
	}
	closeDB(db)
	log.Println("shutdown complete")
}

func openDB(dir, vectorType string) (*engine.DB, error) {
	if vectorType == "" {
		return engine.Open(dir)
	}
	cfg := vector.DefaultConfig()
	var err error
	if cfg.Type, err = vector.ParseIndexType(vectorType); err != nil {
		return nil, err
	}
	return engine.OpenWithConfig(dir, cfg)
}

func closeDB(db *engine.DB) {
	ctx, cancel := context.WithTimeout(context.Background(), shutdownTimeout)
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- db.Close() }()
	select {
	case err := <-done:
		if err != nil {
			log.Printf("close: %v", err)
		}
	case <-ctx.Done():
		log.Printf("close: timed out after %s", shutdownTimeout)
	}
}

func bindHost(addr string) string {
	host, _, err := net.SplitHostPort(addr)
	if err != nil {
		host = addr
		if strings.HasPrefix(addr, ":") {
			host = "0.0.0.0"
		}
		return host
	}
	if host == "" {
		return "0.0.0.0"
	}
	return host
}

func envTruthy(v string) bool {
	switch strings.ToLower(strings.TrimSpace(v)) {
	case "1", "true", "yes", "on":
		return true
	default:
		return false
	}
}
