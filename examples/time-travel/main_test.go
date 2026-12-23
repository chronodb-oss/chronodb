package main

import (
	"bytes"
	"net"
	"testing"

	chronodbv1 "github.com/chronodb-oss/chronodb/gen/go/chronodb/v1"
	"github.com/chronodb-oss/chronodb/internal/engine"
	"github.com/chronodb-oss/chronodb/internal/server"
	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"
)

// The README shows this output. Keep the two in step.
const want = `Recorded: Ada works at Acme, from January 2022.
Replaced: Ada works at Globex, from April 2024.

Where does Ada work now?
  Globex

Where did Ada work in October 2023?
  Acme

Before we recorded the move, where did we think Ada works now?
  Acme
`

func TestRun(t *testing.T) {
	client := startServer(t)
	// The second run finds the facts of the first in the database.
	for i := 1; i <= 2; i++ {
		var out bytes.Buffer
		if err := run(t.Context(), client, &out); err != nil {
			t.Fatalf("run %d: %v", i, err)
		}
		if got := out.String(); got != want {
			t.Errorf("run %d printed:\n%s\nwant:\n%s", i, got, want)
		}
	}
}

func startServer(t *testing.T) chronodbv1.ChronoDBServiceClient {
	t.Helper()
	t.Setenv("CHRONODB_PASSWORD", "") // the example does not log in
	db, err := engine.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := db.Close(); err != nil {
			t.Errorf("close: %v", err)
		}
	})
	lis, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	svc := server.New(db)
	gs := grpc.NewServer(
		grpc.UnaryInterceptor(svc.UnaryAuthInterceptor),
		grpc.StreamInterceptor(svc.StreamAuthInterceptor),
	)
	chronodbv1.RegisterChronoDBServiceServer(gs, svc)
	go func() { _ = gs.Serve(lis) }()
	t.Cleanup(gs.GracefulStop)
	conn, err := grpc.NewClient(lis.Addr().String(), grpc.WithTransportCredentials(insecure.NewCredentials()))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	return chronodbv1.NewChronoDBServiceClient(conn)
}
