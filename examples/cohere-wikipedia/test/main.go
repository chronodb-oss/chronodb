package main

import (
	"fmt"
	"io"
	"log"
	"os"

	"github.com/parquet-go/parquet-go"
)

// WikipediaRecord matches the schema for wikipedia-2023-11-embed-multilingual-v3
type WikipediaRecord struct {
	ID    int64     `parquet:"id"`    // Numerical ID/Index
	URL   string    `parquet:"url"`   // Article URL
	Title string    `parquet:"title"` // Article Title
	Text  string    `parquet:"text"`  // Text chunk content
	Emb   []float32 `parquet:"emb"`   // The 1024-dimensional vector
}

func main() {
	// 1. Path to your downloaded .parquet file
	filePath := "../datasets/0000.parquet"

	file, err := os.Open(filePath)
	if err != nil {
		log.Fatalf("Failed to open file: %v", err)
	}
	defer func() { _ = file.Close() }() // read-only

	// 2. Initialize the Generic Reader
	// This library handles the Parquet mapping automatically based on struct tags.
	reader := parquet.NewGenericReader[WikipediaRecord](file)
	defer func() { _ = reader.Close() }() // read-only

	fmt.Printf("Total Rows in file: %d\n", reader.NumRows())
	fmt.Println("-------------------------------------------------")

	// 3. Process records one-by-one to keep memory usage low
	// Since embeddings are large (1024 floats each), streaming is preferred.
	rows := make([]WikipediaRecord, 1)
	for {
		n, err := reader.Read(rows)
		if n == 0 {
			if err == io.EOF {
				break
			}
			log.Fatalf("Error reading rows: %v", err)
		}

		row := rows[0]
		fmt.Printf("Title: %s\n", row.Title)
		fmt.Printf("Embedding Size: %d\n", len(row.Emb))

		// Optional: Access the first few dimensions of the vector
		if len(row.Emb) > 0 {
			fmt.Printf("First 3 dimensions: %v\n", row.Emb[:3])
		}
		fmt.Println("-------------------------------------------------")

		// For demonstration, we'll stop after 5 rows
		// Remove this check to process the entire file
		// if someCounter > 5 { break }
	}
}
