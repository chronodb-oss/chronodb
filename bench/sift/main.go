package main

import (
	"flag"
	"fmt"
	"io"
	"log"
	"math"
	"os"
	"path/filepath"
	"sort"
	"time"

	"github.com/chronodb-oss/chronodb/internal/core"
	"github.com/chronodb-oss/chronodb/internal/engine"
	"github.com/chronodb-oss/chronodb/internal/index/vector"
	"github.com/chronodb-oss/chronodb/internal/index/vector/hnsw"
	"github.com/chronodb-oss/chronodb/internal/storage/badger"
)

const (
	epoch1EndOrdinal = 499_999
	validAtProbe     = int64(50)
	progressEvery    = 50_000
	snapshotFile     = "hnsw.snap"
	phase4Ef         = 128
	phase4SearchK    = 100
	ingestBatchSize  = 512
)

func main() {
	log.SetFlags(0)

	dataDir := flag.String("data", "./data/sift1m", "directory containing sift_base.fvecs, sift_query.fvecs, sift_groundtruth.ivecs")
	workDirFlag := flag.String("workdir", "", "Badger database directory (empty: create a temp dir)")
	keepWork := flag.Bool("keep-workdir", false, "if workdir was auto-created, do not delete it on exit")
	outPath := flag.String("out", filepath.Join("bench", "sift", "results.json"), "write JSON results to this path")
	useFloat := flag.Bool("float", false, "index raw float32 vectors with L2 (no SQ8); larger on disk, comparable to SIFT float ground truth")
	efConstruction := flag.Int("ef-construction", 64, "HNSW efConstruction (insert beam width); higher improves recall but slows ingestion")
	flag.Parse()
	if flag.NArg() > 0 {
		log.Fatalf("unexpected argument %q: flags after it would be ignored (booleans are -float or -float=true)", flag.Arg(0))
	}

	basePath := filepath.Join(*dataDir, "sift_base.fvecs")
	queryPath := filepath.Join(*dataDir, "sift_query.fvecs")
	gtPath := filepath.Join(*dataDir, "sift_groundtruth.ivecs")

	for _, p := range []string{basePath, queryPath, gtPath} {
		if _, err := os.Stat(p); err != nil {
			log.Fatalf("missing dataset file %q: %v", p, err)
		}
	}

	workDir := *workDirFlag
	var removeWorkdir string
	if workDir == "" {
		d, err := os.MkdirTemp("", "chronodb-sift-*")
		if err != nil {
			log.Fatal(err)
		}
		workDir = d
		if !*keepWork {
			removeWorkdir = d
		}
	}
	if removeWorkdir != "" {
		defer func() {
			_ = os.RemoveAll(removeWorkdir)
		}()
	}

	res := &Results{
		DataDir:   *dataDir,
		WorkDir:   workDir,
		StartedAt: time.Now(),
	}

	siftCfg := vector.IndexConfig{
		Type:           vector.HNSW_SQ8,
		Metric:         vector.L2,
		M:              16,
		EfConstruction: *efConstruction,
		EfSearch:       128,
	}
	if *useFloat {
		siftCfg.Type = vector.HNSW_FLAT
	}

	res.IndexBuild = IndexBuildParams{
		EfConstruction:  siftCfg.EfConstruction,
		M:               siftCfg.M,
		IngestBatchSize: ingestBatchSize,
	}

	// --- Phase 1: ingestion ---
	minV, maxV, dim, baseCount, err := ScanFvecsMinMax(basePath)
	if err != nil {
		log.Fatal(err)
	}
	if baseCount != 1_000_000 {
		log.Printf("warning: expected 1_000_000 base vectors, got %d", baseCount)
	}

	storeOpts := badger.OpenOptions{SyncWrites: false}
	db, err := engine.OpenWithConfigAndStore(workDir, siftCfg, storeOpts)
	if err != nil {
		log.Fatal(err)
	}

	fr, err := OpenFvecs(basePath)
	if err != nil {
		_ = db.Close()
		log.Fatal(err)
	}
	tIngest := time.Now()
	var buf []float32
	var i int64
	batch := make([]*core.Edge, 0, ingestBatchSize)
	flushBatch := func() error {
		if len(batch) == 0 {
			return nil
		}
		if err := db.Executor().IngestBatch(batch); err != nil {
			return err
		}
		batch = batch[:0]
		return nil
	}
	for {
		d, err := fr.NextInto(&buf)
		if err == io.EOF {
			break
		}
		if err != nil {
			_ = fr.Close()
			_ = db.Close()
			log.Fatal(err)
		}
		if d != dim {
			_ = fr.Close()
			_ = db.Close()
			log.Fatalf("dim mismatch %d vs %d", d, dim)
		}
		ord := i
		i++
		vf, vt := temporalWindow(ord)
		e := &core.Edge{
			ID:        uint64(ord) + 1,
			Source:    1,
			Target:    uint64(ord) + 2,
			Relation:  0,
			CommitT:   int64(ord) + 1,
			ValidFrom: vf,
			ValidTo:   vt,
		}
		if *useFloat {
			e.VectorFloat = append([]float32(nil), buf...)
		} else {
			e.Vector = vector.QuantizeSQ8Range(buf, minV, maxV)
		}
		batch = append(batch, e)
		if len(batch) >= ingestBatchSize {
			if err := flushBatch(); err != nil {
				_ = fr.Close()
				_ = db.Close()
				log.Fatal(err)
			}
		}
		if i%progressEvery == 0 {
			log.Printf("ingested %d vectors", i)
		}
	}
	if err := flushBatch(); err != nil {
		_ = fr.Close()
		_ = db.Close()
		log.Fatal(err)
	}
	_ = fr.Close()

	ingestSec := time.Since(tIngest).Seconds()
	disk1, _ := dirSize(workDir)

	p1 := &Phase1Result{
		Vectors:     i,
		Dimensions:  dim,
		WallSeconds: ingestSec,
		EdgesPerSec: float64(i) / math.Max(ingestSec, 1e-9),
		DiskBytes:   disk1,
	}
	if *useFloat {
		p1.IndexMode = "float32"
	} else {
		p1.IndexMode = "sq8"
		p1.SQ8Min = minV
		p1.SQ8Max = maxV
	}
	res.Phase1 = p1
	printPhase1(res.Phase1, res.IndexBuild)

	// --- Phase 2: snapshot + reopen ---
	tClose := time.Now()
	if err := db.Close(); err != nil {
		log.Fatal(err)
	}
	closeSec := time.Since(tClose).Seconds()

	snapPath := filepath.Join(workDir, snapshotFile)
	var snapSize int64
	if st, err := os.Stat(snapPath); err == nil {
		snapSize = st.Size()
	}

	disk2, _ := dirSize(workDir)

	tOpen := time.Now()
	db, err = engine.OpenWithConfigAndStore(workDir, siftCfg, storeOpts)
	if err != nil {
		log.Fatal(err)
	}
	openSec := time.Since(tOpen).Seconds()

	res.Phase2 = &Phase2Result{
		CloseSeconds:        closeSec,
		SnapshotBytes:       snapSize,
		OpenSeconds:         openSec,
		DiskAfterCloseBytes: disk2,
	}
	printPhase2(res.Phase2)

	// L2 + ef will be set per phase
	var g *hnsw.Graph
	var fg *hnsw.FloatGraph
	if *useFloat {
		fg = db.Indexer().Vectors().FloatGraph()
		if fg == nil {
			_ = db.Close()
			log.Fatal("float index: FloatGraph is nil after open")
		}
	} else {
		g = db.Indexer().Vectors().Graph()
	}

	// --- load queries + ground truth (memory) ---
	queries, err := ReadAllFvecs(queryPath)
	if err != nil {
		_ = db.Close()
		log.Fatal(err)
	}
	gt, err := ReadAllIvecs(gtPath)
	if err != nil {
		_ = db.Close()
		log.Fatal(err)
	}
	if len(queries) != len(gt) {
		_ = db.Close()
		log.Fatalf("queries %d != ground truth rows %d", len(queries), len(gt))
	}

	// --- Phase 0: sanity — query #0 vs ground-truth top-1 (ID mapping + distance vs search) ---
	if len(gt[0]) > 0 {
		gtOrd := int(gt[0][0])
		wantEdge := uint64(gtOrd) + 1
		baseVec, errRead := ReadFvecAt(basePath, gtOrd)
		if errRead != nil {
			log.Printf("phase0: could not read base vector at ordinal %d: %v", gtOrd, errRead)
		} else {
			rawL2 := hnsw.EuclideanFloat32(queries[0], baseVec)
			fmt.Printf("\n=== Phase 0: Sanity (query #0 vs GT ordinal %d, edge ID %d) ===\n", gtOrd, wantEdge)
			fmt.Printf("raw_float32_L2(query, sift_base[%d]): %.6f\n", gtOrd, rawL2)
			st := db.Store()
			if *useFloat {
				if ed, err := st.GetEdge(wantEdge); err == nil && len(ed.VectorFloat) > 0 {
					idxL2 := hnsw.EuclideanFloat32(queries[0], ed.VectorFloat)
					fmt.Printf("index_L2(query, stored VectorFloat): %.6f\n", idxL2)
				}
			} else {
				q8 := vector.QuantizeSQ8Range(queries[0], minV, maxV)
				if ed, err := st.GetEdge(wantEdge); err == nil && len(ed.Vector) > 0 {
					idxL2 := hnsw.EuclideanDistance(q8, ed.Vector)
					fmt.Printf("index_L2(quantized query, stored SQ8): %.6f\n", idxL2)
				}
			}
			if *useFloat {
				fg.EfSearch = 512
			} else {
				g.EfSearch = 512
			}
			vs, errS := db.Indexer().Vectors().SearchWithRange(queries[0], 100, vector.NoTemporalFilter, nil, minV, maxV)
			if errS != nil {
				log.Printf("phase0 search: %v", errS)
			} else {
				rank := -1
				for i, r := range vs {
					if r.ID == wantEdge {
						rank = i + 1
						break
					}
				}
				if rank < 0 {
					fmt.Printf("GT edge ID %d not in top-%d (ef=512)\n", wantEdge, len(vs))
				} else {
					fmt.Printf("GT edge ID %d at rank %d in top-%d (ef=512)\n", wantEdge, rank, len(vs))
				}
			}
		}
	}

	// --- Phase 3: recall @ ef ---
	efs := []int{64, 128, 256, 512}
	setEfSearch := func(ef int) {
		if *useFloat {
			fg.EfSearch = ef
		} else {
			g.EfSearch = ef
		}
	}
	for _, ef := range efs {
		setEfSearch(ef)
		t0 := time.Now()
		var sumRecall float64
		lat := make([]int64, 0, len(queries))
		for qi, q := range queries {
			tq := time.Now()
			vs, err := db.Indexer().Vectors().SearchWithRange(q, 10, vector.NoTemporalFilter, nil, minV, maxV)
			if err != nil {
				_ = db.Close()
				log.Fatal(err)
			}
			lat = append(lat, time.Since(tq).Nanoseconds())
			pred := make([]uint64, len(vs))
			for j, r := range vs {
				pred[j] = r.ID
			}
			sumRecall += recallAt10(pred, gt[qi])
			if (qi+1)%2000 == 0 {
				log.Printf("phase3 ef=%d: %d/%d queries", ef, qi+1, len(queries))
			}
		}
		wall := time.Since(t0).Seconds()
		sort.Slice(lat, func(i, j int) bool { return lat[i] < lat[j] })
		p3 := Phase3Result{
			EfSearch:     ef,
			Queries:      len(queries),
			MeanRecall10: sumRecall / float64(len(queries)),
			P50LatencyMs: float64(percentileSorted(lat, 50)) / 1e6,
			P95LatencyMs: float64(percentileSorted(lat, 95)) / 1e6,
			P99LatencyMs: float64(percentileSorted(lat, 99)) / 1e6,
			QPS:          float64(len(queries)) / math.Max(wall, 1e-9),
			WallSeconds:  wall,
		}
		res.Phase3 = append(res.Phase3, p3)
	}
	printPhase3(res.Phase3)

	// --- Phase 4: temporal ---
	setEfSearch(phase4Ef)
	store := db.Store()
	var sumIn, sumPost float64
	var sumRecIn, sumRecPost float64
	for qi, q := range queries {
		t1 := time.Now()
		vsIn, err := db.Indexer().Vectors().SearchWithRange(q, 10, validAtProbe, nil, minV, maxV)
		if err != nil {
			_ = db.Close()
			log.Fatal(err)
		}
		sumIn += time.Since(t1).Seconds() * 1000

		t2 := time.Now()
		vsAll, err := db.Indexer().Vectors().SearchWithRange(q, phase4SearchK, vector.NoTemporalFilter, nil, minV, maxV)
		if err != nil {
			_ = db.Close()
			log.Fatal(err)
		}
		picked := postFilterTemporal(vsAll, store, validAtProbe, 10)
		sumPost += time.Since(t2).Seconds() * 1000

		predIn := idsFromResults(vsIn)
		predPost := picked
		truth := groundTruthEdgeIDsEpoch1(gt[qi], 10)
		sumRecIn += recallSubset(predIn, truth)
		sumRecPost += recallSubset(predPost, truth)

		if (qi+1)%2000 == 0 {
			log.Printf("phase4: %d/%d queries", qi+1, len(queries))
		}
	}
	nq := float64(len(queries))
	res.Phase4 = &Phase4Result{
		EfSearch:          phase4Ef,
		ValidAt:           validAtProbe,
		InTraversalMeanMs: sumIn / nq,
		PostFilterMeanMs:  sumPost / nq,
		Speedup:           (sumPost / nq) / math.Max(sumIn/nq, 1e-12),
		RecallInTraversal: sumRecIn / nq,
		RecallPostFilter:  sumRecPost / nq,
	}
	printPhase4(res.Phase4)

	if err := db.Close(); err != nil {
		log.Fatal(err)
	}

	res.EndedAt = time.Now()
	if err := writeResultsJSON(*outPath, res); err != nil {
		log.Fatalf("write results: %v", err)
	}
	fmt.Printf("\nWrote JSON results to %s\n", *outPath)
}

func temporalWindow(ordinal int64) (validFrom, validTo int64) {
	if ordinal <= epoch1EndOrdinal {
		return 0, 100
	}
	return 101, 200
}

func dirSize(root string) (int64, error) {
	var size int64
	err := filepath.Walk(root, func(_ string, info os.FileInfo, err error) error {
		if err != nil {
			return err
		}
		if !info.IsDir() {
			size += info.Size()
		}
		return nil
	})
	return size, err
}

func recallAt10(pred []uint64, gtOrd []int32) float64 {
	set := make(map[uint64]struct{}, len(pred))
	for _, id := range pred {
		set[id] = struct{}{}
	}
	den := 10
	if len(gtOrd) < den {
		den = len(gtOrd)
	}
	if den == 0 {
		return 0
	}
	hit := 0
	for i := 0; i < den; i++ {
		eid := uint64(gtOrd[i]) + 1
		if _, ok := set[eid]; ok {
			hit++
		}
	}
	return float64(hit) / float64(den)
}

func groundTruthEdgeIDsEpoch1(gtRow []int32, need int) []uint64 {
	out := make([]uint64, 0, need)
	for _, ord := range gtRow {
		if ord < 0 || ord > epoch1EndOrdinal {
			continue
		}
		out = append(out, uint64(ord)+1)
		if len(out) >= need {
			break
		}
	}
	return out
}

func recallSubset(pred, truth []uint64) float64 {
	if len(truth) == 0 {
		return 1
	}
	set := make(map[uint64]struct{}, len(pred))
	for _, id := range pred {
		set[id] = struct{}{}
	}
	hit := 0
	for _, t := range truth {
		if _, ok := set[t]; ok {
			hit++
		}
	}
	return float64(hit) / float64(len(truth))
}

func idsFromResults(vs []vector.SearchResult) []uint64 {
	out := make([]uint64, len(vs))
	for i, r := range vs {
		out[i] = r.ID
	}
	return out
}

func postFilterTemporal(vs []vector.SearchResult, store *badger.Store, validAt int64, want int) []uint64 {
	var out []uint64
	for _, r := range vs {
		e, err := store.GetEdge(r.ID)
		if err != nil {
			continue
		}
		if e.IsValidAt(validAt) {
			out = append(out, r.ID)
			if len(out) >= want {
				break
			}
		}
	}
	return out
}

func percentileSorted(sorted []int64, p float64) int64 {
	if len(sorted) == 0 {
		return 0
	}
	// nearest-rank: ceil(p/100 * n)
	rank := int(math.Ceil(p/100.0*float64(len(sorted)))) - 1
	if rank < 0 {
		rank = 0
	}
	if rank >= len(sorted) {
		rank = len(sorted) - 1
	}
	return sorted[rank]
}
