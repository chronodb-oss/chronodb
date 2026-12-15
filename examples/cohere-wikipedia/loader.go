package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"time"

	parquet "github.com/parquet-go/parquet-go"

	"github.com/chronodb-oss/chronodb/internal/core"
	"github.com/chronodb-oss/chronodb/internal/engine"
)

const ingestBatchSize = 1000

// CohereRow matches Cohere Wikipedia parquet columns (English shard).
//
// Embeddings are almost always a nested Parquet LIST, not a flat primitive column.
// parquet-go needs the `list` tag to map that structure onto a Go slice; without it,
// Emb stays empty and ingestion skips rows.
//
// The shard schema is `emb (List) { repeated group list { optional float item } }`, so the
// struct mirrors that nesting: list -> item (float32).
type CohereRow struct {
	ID    string `parquet:"_id"`
	URL   string `parquet:"url"`
	Title string `parquet:"title"`
	Text  string `parquet:"text"`
	Emb   struct {
		List []struct {
			Item float32 `parquet:"item"`
		} `parquet:"list"`
	} `parquet:"emb"`
}

// LoadParquet streams rows from a Parquet file and ingests them via IngestBatch.
func LoadParquet(db *engine.DB, filePath string, maxRows int) error {
	f, err := os.Open(filePath)
	if err != nil {
		return fmt.Errorf("open parquet: %w", err)
	}
	defer func() { _ = f.Close() }() // read-only

	r := parquet.NewGenericReader[CohereRow](f)
	defer func() { _ = r.Close() }() // read-only

	buf := make([]CohereRow, ingestBatchSize)
	var rowsProcessed int
	var edgesWritten int

	for rowsProcessed < maxRows {
		chunk := maxRows - rowsProcessed
		if chunk > ingestBatchSize {
			chunk = ingestBatchSize
		}
		sub := buf[:chunk]

		n, err := r.Read(sub)
		if err != nil && !errors.Is(err, io.EOF) {
			return fmt.Errorf("parquet read: %w", err)
		}
		if n == 0 {
			break
		}

		batch := make([]*core.Edge, 0, n)
		now := time.Now().UnixNano()
		for i := 0; i < n; i++ {
			row := sub[i]
			vec := rowEmb(row)
			if rowsProcessed == 0 && i == 0 {
				if len(vec) >= 5 {
					fmt.Printf("Debug: First row vector: %v\n", vec[:5])
				} else {
					fmt.Printf("Debug: First row vector: %v (len=%d)\n", vec, len(vec))
				}
			}
			if len(vec) == 0 {
				continue
			}

			id := db.NextEdgeID()
			pb, err := json.Marshal(payloadDoc{
				ID:    row.ID,
				URL:   row.URL,
				Title: row.Title,
				Text:  row.Text,
			})
			if err != nil {
				return fmt.Errorf("marshal payload: %w", err)
			}

			e := &core.Edge{
				ID:          id,
				Source:      0,
				Target:      id,
				Relation:    0,
				VectorFloat: vec,
				CommitT:     now,
				ValidFrom:   DefaultValidFromUnix,
				ValidTo:     core.CurrentValidTo,
				Payload:     pb,
			}
			batch = append(batch, e)
		}

		if len(batch) > 0 {
			if err := db.Executor().IngestBatch(batch); err != nil {
				return fmt.Errorf("ingest batch: %w", err)
			}
			edgesWritten += len(batch)
		}
		rowsProcessed += n

		if rowsProcessed%10000 == 0 || rowsProcessed >= maxRows {
			fmt.Printf("read %d parquet rows, wrote %d edges with embeddings\n", rowsProcessed, edgesWritten)
		}
	}

	fmt.Printf("done: read %d parquet rows, wrote %d edges (limit %d rows)\n", rowsProcessed, edgesWritten, maxRows)
	if edgesWritten == 0 {
		return fmt.Errorf("no embeddings ingested: check Parquet schema (expect column \"emb\" as LIST of floats); try parquet-tools or inspect tags in loader.go")
	}
	return nil
}

func rowEmb(row CohereRow) []float32 {
	out := make([]float32, 0, len(row.Emb.List))
	for _, it := range row.Emb.List {
		out = append(out, it.Item)
	}
	return out
}
