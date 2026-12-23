// Command time-travel replaces a fact and then asks about it at different times.
//
// It needs a running chronod on the default address and downloads nothing:
//
//	go run ./cmd/chronod --db ./data
//	go run ./examples/time-travel
package main

import (
	"context"
	"crypto/rand"
	"fmt"
	"io"
	"log"
	"os"
	"time"

	chronodbv1 "github.com/chronodb-oss/chronodb/gen/go/chronodb/v1"
	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"
)

// Graph nodes. The ids are the caller's to choose.
const (
	ada    = 1
	acme   = 2
	globex = 3
)

// Hand-written stand-ins for embeddings. The question is closer to the Acme fact, so only time
// can make Globex the answer.
var (
	whereDoesAdaWork = []float32{1, 0, 0, 0}
	adaAtAcme        = []float32{0.9, 0.1, 0, 0}
	adaAtGlobex      = []float32{0.8, 0, 0.2, 0}
)

func main() {
	conn, err := grpc.NewClient("127.0.0.1:50051", grpc.WithTransportCredentials(insecure.NewCredentials()))
	if err != nil {
		log.Fatal(err)
	}
	defer func() { _ = conn.Close() }()

	if err := run(context.Background(), chronodbv1.NewChronoDBServiceClient(conn), os.Stdout); err != nil {
		log.Fatal(err)
	}
}

func run(ctx context.Context, client chronodbv1.ChronoDBServiceClient, out io.Writer) error {
	say := func(format string, args ...any) { _, _ = fmt.Fprintf(out, format+"\n", args...) }

	// Valid time, when a fact is true in the world, is in Unix seconds.
	january2022 := time.Date(2022, time.January, 1, 0, 0, 0, 0, time.UTC).Unix()
	october2023 := time.Date(2023, time.October, 1, 0, 0, 0, 0, time.UTC).Unix()
	april2024 := time.Date(2024, time.April, 1, 0, 0, 0, 0, time.UTC).Unix()

	// Every run writes its own facts. The tag keeps those of earlier runs out of the answers.
	tags := []*chronodbv1.Tag{{Key: "run", Value: rand.Text()}}

	stream, err := client.Ingest(ctx)
	if err != nil {
		return fmt.Errorf("ingest: %w", err)
	}
	// If Send fails, CloseAndRecv returns the reason.
	_ = stream.Send(&chronodbv1.IngestRequest{Edges: []*chronodbv1.Edge{{
		FromNode:  ada,
		Relation:  "works_at",
		ToNode:    acme,
		ValidFrom: january2022,
		Vector:    adaAtAcme,
		Payload:   []byte("Acme"),
		Tags:      tags,
	}}})
	ingested, err := stream.CloseAndRecv()
	if err != nil {
		return fmt.Errorf("ingest: %w", err)
	}
	acmeID := ingested.Ids[0]
	say("Recorded: Ada works at Acme, from January 2022.")

	// Commit time, when the database recorded a fact, is in Unix nanoseconds and set by the server.
	stored, err := client.GetEdge(ctx, &chronodbv1.GetEdgeRequest{Id: acmeID})
	if err != nil {
		return fmt.Errorf("get edge: %w", err)
	}
	beforeTheMove := stored.Edge.CommitT

	// One atomic write ends the Acme fact and starts the Globex one. It inherits the start node,
	// the relation and the tags.
	if _, err := client.SupersedeEdge(ctx, &chronodbv1.SupersedeEdgeRequest{
		Id: acmeID,
		At: april2024,
		Successor: &chronodbv1.Edge{
			ToNode:  globex,
			Vector:  adaAtGlobex,
			Payload: []byte("Globex"),
		},
	}); err != nil {
		return fmt.Errorf("supersede edge: %w", err)
	}
	say("Replaced: Ada works at Globex, from April 2024.")

	now := time.Now().Unix()
	for _, q := range []struct {
		text          string
		validAt, asOf int64 // asOf 0 means everything known today
	}{
		{"Where does Ada work now?", now, 0},
		{"Where did Ada work in October 2023?", october2023, 0},
		{"Before we recorded the move, where did we think Ada works now?", now, beforeTheMove},
	} {
		res, err := client.Search(ctx, &chronodbv1.SearchRequest{
			QueryVector: whereDoesAdaWork,
			K:           2, // room for both facts, though only one is true at a time
			ValidAt:     q.validAt,
			AsOf:        q.asOf,
			Tags:        tags,
		})
		if err != nil {
			return fmt.Errorf("search: %w", err)
		}
		if len(res.Results) != 1 {
			return fmt.Errorf("%s got %d answers, want 1", q.text, len(res.Results))
		}
		say("\n%s\n  %s", q.text, res.Results[0].Payload)
	}
	return nil
}
