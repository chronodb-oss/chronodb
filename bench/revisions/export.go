package main

import (
	"bufio"
	"encoding/binary"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
)

// exportRun writes everything another engine needs to repeat this run: the vectors by round and
// fact, the queries, and the right answers as fact numbers. Files hold little-endian float32 or
// int32 values. Round r is valid during [(r+1)*roundLen, (r+2)*roundLen), the last one for good.
func (b *bench) exportRun(last, middle int, now, then int64) error {
	if err := os.MkdirAll(b.export, 0o755); err != nil {
		return err
	}
	rounds := make([]any, len(b.vecs))
	for i, vecs := range b.vecs {
		rounds[i] = vecs
	}
	if err := b.writeFile("vectors.f32", rounds...); err != nil {
		return err
	}
	if err := b.writeFile("queries.f32", b.queries); err != nil {
		return err
	}
	for _, t := range []struct {
		name   string
		round  int
		tagged bool
	}{{"now", last, false}, {"tenant", last, true}, {"past", middle, false}} {
		factOf := make(map[uint64]int32, len(b.base))
		for f, id := range b.ids[t.round] {
			factOf[id] = int32(f)
		}
		var facts []int32
		for _, ids := range b.truth(t.round, t.tagged) {
			for _, id := range ids {
				facts = append(facts, factOf[id])
			}
		}
		if err := b.writeFile("truth_"+t.name+".i32", facts); err != nil {
			return err
		}
	}
	meta, err := json.MarshalIndent(map[string]any{
		"revisions": b.revisions, "facts": len(b.base), "dims": len(b.base[0]), "queries": len(b.queries),
		"tenants": b.tenants, "k": topK, "round_len": roundLen, "past_round": middle, "now": now, "past": then,
	}, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(b.export, "meta.json"), append(meta, '\n'), 0o644)
}

// writeFile accepts []int32 or [][]float32 parts.
func (b *bench) writeFile(name string, parts ...any) (err error) {
	f, err := os.Create(filepath.Join(b.export, name))
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, f.Close()) }()
	w := bufio.NewWriterSize(f, 1<<20)
	for _, p := range parts {
		rows, ok := p.([][]float32)
		if !ok {
			if err := binary.Write(w, binary.LittleEndian, p); err != nil {
				return err
			}
			continue
		}
		for _, row := range rows {
			if err := binary.Write(w, binary.LittleEndian, row); err != nil {
				return err
			}
		}
	}
	return w.Flush()
}
