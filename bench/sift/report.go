package main

import (
	"encoding/json"
	"fmt"
	"os"
	"time"
)

// IndexBuildParams records HNSW and ingest settings so JSON runs are comparable.
type IndexBuildParams struct {
	EfConstruction  int `json:"ef_construction"`
	M               int `json:"m"`
	IngestBatchSize int `json:"ingest_batch_size"`
}

// Results aggregates all benchmark phases for JSON export.
type Results struct {
	DataDir    string           `json:"data_dir"`
	WorkDir    string           `json:"work_dir"`
	IndexBuild IndexBuildParams `json:"index_build"`
	Phase1     *Phase1Result    `json:"phase1_ingestion,omitempty"`
	Phase2     *Phase2Result    `json:"phase2_snapshot,omitempty"`
	Phase3     []Phase3Result   `json:"phase3_recall,omitempty"`
	Phase4     *Phase4Result    `json:"phase4_temporal,omitempty"`
	StartedAt  time.Time        `json:"started_at"`
	EndedAt    time.Time        `json:"ended_at"`
}

// Phase1Result is ingestion throughput and disk usage.
type Phase1Result struct {
	IndexMode   string  `json:"index_mode"` // "sq8" or "float32"
	Vectors     int64   `json:"vectors"`
	Dimensions  int     `json:"dimensions"`
	SQ8Min      float32 `json:"sq8_min,omitempty"`
	SQ8Max      float32 `json:"sq8_max,omitempty"`
	WallSeconds float64 `json:"wall_seconds"`
	EdgesPerSec float64 `json:"edges_per_sec"`
	DiskBytes   int64   `json:"disk_bytes"`
}

// Phase2Result is snapshot export + recovery timing.
type Phase2Result struct {
	CloseSeconds        float64 `json:"close_seconds"`
	SnapshotBytes       int64   `json:"snapshot_bytes"`
	OpenSeconds         float64 `json:"open_seconds"`
	DiskAfterCloseBytes int64   `json:"disk_after_close_bytes"`
}

// Phase3Result is recall and latency at one EfSearch.
type Phase3Result struct {
	EfSearch     int     `json:"ef_search"`
	Queries      int     `json:"queries"`
	MeanRecall10 float64 `json:"mean_recall_at_10"`
	P50LatencyMs float64 `json:"p50_latency_ms"`
	P95LatencyMs float64 `json:"p95_latency_ms"`
	P99LatencyMs float64 `json:"p99_latency_ms"`
	QPS          float64 `json:"qps"`
	WallSeconds  float64 `json:"wall_seconds"`
}

// Phase4Result compares temporal gating vs post-filtering.
type Phase4Result struct {
	EfSearch          int     `json:"ef_search"`
	ValidAt           int64   `json:"valid_at"`
	InTraversalMeanMs float64 `json:"in_traversal_mean_ms"`
	PostFilterMeanMs  float64 `json:"post_filter_mean_ms"`
	Speedup           float64 `json:"speedup_post_over_in"`
	RecallInTraversal float64 `json:"recall_in_traversal_epoch1"`
	RecallPostFilter  float64 `json:"recall_post_filter_epoch1"`
}

func writeResultsJSON(path string, r *Results) error {
	b, err := json.MarshalIndent(r, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(path, b, 0o644)
}

func printPhase(title string) {
	fmt.Printf("\n=== %s ===\n", title)
}

func printPhase1(p *Phase1Result, build IndexBuildParams) {
	printPhase("Phase 1: Ingestion")
	fmt.Printf("ef_construction: %d  M: %d  ingest_batch: %d\n", build.EfConstruction, build.M, build.IngestBatchSize)
	fmt.Printf("index_mode:     %s\n", p.IndexMode)
	fmt.Printf("vectors:        %d\n", p.Vectors)
	fmt.Printf("dimensions:     %d\n", p.Dimensions)
	if p.IndexMode != "float32" {
		fmt.Printf("sq8_range:      [%.4f, %.4f]\n", p.SQ8Min, p.SQ8Max)
	}
	fmt.Printf("wall_time:      %s\n", time.Duration(p.WallSeconds*float64(time.Second)))
	fmt.Printf("edges_per_sec:  %.0f\n", p.EdgesPerSec)
	fmt.Printf("disk_usage:     %s\n", humanBytes(p.DiskBytes))
}

func printPhase2(p *Phase2Result) {
	printPhase("Phase 2: Snapshot persistence")
	fmt.Printf("close_time:     %s (export snapshot + shutdown)\n", time.Duration(p.CloseSeconds*float64(time.Second)))
	fmt.Printf("snapshot_size:  %s\n", humanBytes(p.SnapshotBytes))
	fmt.Printf("open_time:      %s (import + delta catch-up)\n", time.Duration(p.OpenSeconds*float64(time.Second)))
	fmt.Printf("disk_after:     %s\n", humanBytes(p.DiskAfterCloseBytes))
}

func printPhase3(rows []Phase3Result) {
	printPhase("Phase 3: Recall@10 vs ground truth (full index)")
	for _, p := range rows {
		fmt.Printf("\n  EfSearch=%d\n", p.EfSearch)
		fmt.Printf("    mean_recall@10:  %.4f\n", p.MeanRecall10)
		fmt.Printf("    p50/p95/p99 ms:  %.3f / %.3f / %.3f\n", p.P50LatencyMs, p.P95LatencyMs, p.P99LatencyMs)
		fmt.Printf("    qps:               %.1f\n", p.QPS)
		fmt.Printf("    wall_time:         %s\n", time.Duration(p.WallSeconds*float64(time.Second)))
	}
}

func printPhase4(p *Phase4Result) {
	printPhase("Phase 4: Temporal gating (epoch-1 @ ValidAt=50)")
	fmt.Printf("ef_search:              %d\n", p.EfSearch)
	fmt.Printf("valid_at:               %d\n", p.ValidAt)
	fmt.Printf("in_traversal_mean_ms: %.4f\n", p.InTraversalMeanMs)
	fmt.Printf("post_filter_mean_ms:    %.4f\n", p.PostFilterMeanMs)
	fmt.Printf("speedup (post/in):      %.2fx\n", p.Speedup)
	fmt.Printf("recall (in-traversal):  %.4f (epoch-1 GT)\n", p.RecallInTraversal)
	fmt.Printf("recall (post-filter):   %.4f (epoch-1 GT)\n", p.RecallPostFilter)
}

func humanBytes(n int64) string {
	if n < 1024 {
		return fmt.Sprintf("%d B", n)
	}
	if n < 1024*1024 {
		return fmt.Sprintf("%.2f KB", float64(n)/1024)
	}
	if n < 1024*1024*1024 {
		return fmt.Sprintf("%.2f MB", float64(n)/(1024*1024))
	}
	return fmt.Sprintf("%.2f GB", float64(n)/(1024*1024*1024))
}
