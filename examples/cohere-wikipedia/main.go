package main

import (
	"errors"
	"flag"
	"fmt"
	"log"

	"github.com/chronodb-oss/chronodb/internal/engine"
	"github.com/chronodb-oss/chronodb/internal/index/vector"
)

func main() {
	dataPath := flag.String("data", "datasets/0000.parquet", "path to Cohere Wikipedia .parquet shard")
	dbDir := flag.String("db", "tmp/showcase-db", "ChronoDB data directory")
	maxRows := flag.Int("n", 50000, "max parquet rows to ingest")
	runDemo := flag.Bool("demo", true, "run time-travel showcase after load")
	flag.Parse()

	// EfSearch / M / EfConstruction: higher values reduce greedy search getting trapped after
	// bulk ingest; the showcase also inserts a small cluster of identical late vectors (see demo.go).
	cfg := vector.IndexConfig{
		Type:           vector.HNSW_FLAT,
		Metric:         vector.Cosine,
		M:              32,
		EfConstruction: 400,
		EfSearch:       512,
	}

	if err := run(*dbDir, cfg, *dataPath, *maxRows, *runDemo); err != nil {
		log.Fatal(err)
	}
}

// run owns the DB lifetime so Close (HNSW snapshot + Badger flush) runs even when loading or
// the demo fails; log.Fatal in main would otherwise skip deferred cleanup.
func run(dbDir string, cfg vector.IndexConfig, dataPath string, maxRows int, runDemo bool) (err error) {
	db, err := engine.OpenWithConfig(dbDir, cfg)
	if err != nil {
		return fmt.Errorf("open db: %w", err)
	}
	defer func() {
		if cerr := db.Close(); cerr != nil {
			err = errors.Join(err, fmt.Errorf("close db: %w", cerr))
		}
	}()

	fmt.Printf("Loading up to %d rows from %s …\n", maxRows, dataPath)
	if err := LoadParquet(db, dataPath, maxRows); err != nil {
		return fmt.Errorf("load: %w", err)
	}

	if runDemo {
		if err := RunShowcase(db); err != nil {
			return fmt.Errorf("demo: %w", err)
		}
	} else {
		fmt.Println("Skip demo (-demo=false).")
	}
	return nil
}
