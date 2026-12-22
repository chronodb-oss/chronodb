package main

import (
	"encoding/hex"
	"flag"
	"fmt"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/chronodb-oss/chronodb/internal/core"
	"github.com/chronodb-oss/chronodb/internal/index/attribute"
	"github.com/chronodb-oss/chronodb/internal/index/graph"
	"github.com/chronodb-oss/chronodb/internal/storage/badger"
)

func main() {
	os.Exit(run(os.Args[1:]))
}

// run executes the CLI and returns the process exit code. It never calls os.Exit itself, so
// the deferred store close (Badger flush) always runs.
func run(args []string) (code int) {
	var dbPath string
outer:
	for len(args) > 0 {
		switch args[0] {
		case "--db":
			if len(args) < 2 {
				fmt.Fprintln(os.Stderr, "chronicle: --db requires a path")
				return 2
			}
			dbPath = args[1]
			args = args[2:]
		default:
			break outer
		}
	}
	if dbPath == "" {
		fmt.Fprintln(os.Stderr, "usage: chronicle --db <path> <command> ...")
		return 2
	}
	if len(args) < 1 {
		usage()
		return 2
	}

	store, err := badger.Open(dbPath)
	if err != nil {
		fmt.Fprintf(os.Stderr, "open store: %v\n", err)
		return 1
	}
	defer func() {
		if err := store.Close(); err != nil {
			fmt.Fprintf(os.Stderr, "close store: %v\n", err)
			if code == 0 {
				code = 1
			}
		}
	}()

	reg := attribute.NewRegistry(store)
	if err := reg.Hydrate(); err != nil {
		fmt.Fprintf(os.Stderr, "read dictionaries: %v\n", err)
		return 1
	}

	switch args[0] {
	case "inspect":
		if len(args) != 2 {
			fmt.Fprintln(os.Stderr, "usage: chronicle --db <path> inspect <edgeID>")
			return 2
		}
		id, err := strconv.ParseUint(args[1], 10, 64)
		if err != nil {
			fmt.Fprintf(os.Stderr, "edge ID: %v\n", err)
			return 2
		}
		if err := cmdInspect(store, reg, id); err != nil {
			fmt.Fprintf(os.Stderr, "%v\n", err)
			return 1
		}
	case "keys":
		keysFS := flag.NewFlagSet("keys", flag.ContinueOnError)
		limit := keysFS.Int("limit", 0, "max keys to print (0 = unlimited)")
		if err := keysFS.Parse(args[1:]); err != nil {
			return 2
		}
		rest := keysFS.Args()
		if len(rest) != 1 {
			fmt.Fprintln(os.Stderr, "usage: chronicle --db <path> keys [-limit N] <prefix>")
			return 2
		}
		if err := cmdKeys(store, []byte(rest[0]), *limit); err != nil {
			fmt.Fprintf(os.Stderr, "%v\n", err)
			return 1
		}
	case "graph":
		if len(args) != 2 {
			fmt.Fprintln(os.Stderr, "usage: chronicle --db <path> graph <nodeID>")
			return 2
		}
		nid, err := strconv.ParseUint(args[1], 10, 64)
		if err != nil {
			fmt.Fprintf(os.Stderr, "node ID: %v\n", err)
			return 2
		}
		if err := cmdGraph(store, reg, nid); err != nil {
			fmt.Fprintf(os.Stderr, "%v\n", err)
			return 1
		}
	default:
		usage()
		return 2
	}
	return 0
}

func usage() {
	fmt.Fprintf(os.Stderr, `chronicle — ChronoDB inspection CLI

Usage:
  chronicle --db <path> inspect <edgeID>
  chronicle --db <path> keys [-limit N] <prefix>
  chronicle --db <path> graph <nodeID>
`)
}

func cmdInspect(store *badger.Store, reg *attribute.Registry, id uint64) error {
	e, err := store.GetEdge(id)
	if err != nil {
		return err
	}
	fmt.Printf("Edge ID:      %d\n", e.ID)
	fmt.Printf("Source:       %d\n", e.Source)
	fmt.Printf("Target:       %d\n", e.Target)
	fmt.Printf("Relation:     %s\n", relationLabel(reg, e.Relation))
	fmt.Printf("CommitT:      %d (%s)\n", e.CommitT, time.Unix(0, e.CommitT).UTC().Format(time.RFC3339Nano))
	fmt.Printf("ValidFrom:    %d (%s)\n", e.ValidFrom, validTime(e.ValidFrom).Format(time.RFC3339))
	validToStr := fmt.Sprintf("%d (%s, exclusive)", e.ValidTo, validTime(e.ValidTo).Format(time.RFC3339))
	if e.ValidTo == core.CurrentValidTo {
		validToStr = "current (MaxInt64)"
	}
	fmt.Printf("ValidTo:      %s\n", validToStr)
	tags := make([]string, len(e.AttrIDs))
	for i, id := range e.AttrIDs {
		tags[i], _ = reg.ResolveTag(id)
	}
	fmt.Printf("Tags:         %q\n", tags)
	if len(e.VectorFloat) > 0 {
		printVector("float32", e.VectorFloat)
	} else {
		printVector("sq8", e.Vector)
	}
	fmt.Printf("Payload (%d bytes): %s\n", len(e.Payload), summarizePayload(e.Payload))
	return nil
}

func printVector[T int8 | float32](typ string, v []T) {
	fmt.Printf("Vector len:   %d (%s)\n", len(v), typ)
	if len(v) > 0 && len(v) <= 32 {
		fmt.Printf("Vector:       %v\n", v)
	}
}

func relationLabel(reg *attribute.Registry, id uint16) string {
	if id == 0 {
		return "(none)"
	}
	return fmt.Sprintf("%q", reg.RelationName(id))
}

func summarizePayload(p []byte) string {
	if len(p) == 0 {
		return "(empty)"
	}
	s := string(p)
	if len(s) > 200 {
		return s[:200] + "..."
	}
	return s
}

func cmdKeys(store *badger.Store, prefix []byte, limit int) error {
	kvs, err := store.ScanKeys(prefix, limit)
	if err != nil {
		return err
	}
	for _, kv := range kvs {
		fmt.Printf("%s\n", formatKeyValue(kv.Key, kv.Value))
	}
	return nil
}

func formatKeyValue(key, val []byte) string {
	var b strings.Builder
	b.WriteString(hex.EncodeToString(key))
	b.WriteString("  ")
	b.WriteString(decodeKeyHuman(key))
	if len(val) > 0 {
		fmt.Fprintf(&b, "  val=%d bytes", len(val))
	}
	return b.String()
}

func decodeKeyHuman(key []byte) string {
	if len(key) < 2 {
		return "(short key)"
	}
	p := string(key[:2])
	switch p {
	case "e:":
		if len(key) >= 10 {
			return fmt.Sprintf("e:edgeID=%d", badger.DecodeEdgeKey(key))
		}
	case "g:":
		if len(key) >= 20 {
			s, r, t := badger.DecodeGraphKey(key)
			return fmt.Sprintf("g:src=%d rel=%d tgt=%d", s, r, t)
		}
	case "r:":
		if len(key) >= 20 {
			tgt, r, src := badger.DecodeReverseGraphKey(key)
			return fmt.Sprintf("r:tgt=%d rel=%d src=%d", tgt, r, src)
		}
	case "t:":
		if len(key) >= 18 {
			vf, id := badger.DecodeTemporalKey(key)
			return fmt.Sprintf("t:validFrom=%d edgeID=%d", vf, id)
		}
	case "c:":
		if len(key) >= 18 {
			ct, id := badger.DecodeCommitKey(key)
			return fmt.Sprintf("c:commitT=%d edgeID=%d", ct, id)
		}
	case "a:":
		if len(key) >= 6 {
			return fmt.Sprintf("a:tagID=%d", badger.DecodeRegistryTagKey(key))
		}
	case "k:":
		if len(key) >= 6 {
			return fmt.Sprintf("k:keyID=%d", badger.DecodeKeyNameKey(key))
		}
	case "n:":
		if len(key) >= 4 {
			return fmt.Sprintf("n:relation=%d", badger.DecodeRelationKey(key))
		}
	case "m:":
		return string(key)
	case "b:":
		if len(key) >= 6 {
			return fmt.Sprintf("b:tagID=%d", badger.DecodeBitmapKey(key))
		}
	}
	return p + "…"
}

func cmdGraph(store *badger.Store, reg *attribute.Registry, nodeID uint64) error {
	eng := graph.NewEngine(store)
	validAt := core.NowValidTime()

	fmt.Printf("Node %d (validAt=%s)\n", nodeID, validTime(validAt).Format(time.RFC3339))

	fmt.Println("  OUT:")
	fwd := eng.ForwardIter(nodeID, validAt, 0)
	for fwd.Next() {
		e := fwd.Edge()
		fmt.Printf("    -> %d  rel=%s  valid [%s .. %s]\n", e.Target, relationLabel(reg, e.Relation),
			validTime(e.ValidFrom).Format(time.DateOnly),
			validToLabel(e.ValidTo))
	}
	if err := fwd.Err(); err != nil {
		_ = fwd.Close()
		return err
	}
	if err := fwd.Close(); err != nil {
		return err
	}

	fmt.Println("  IN:")
	rev := eng.ReverseIter(nodeID, validAt, 0)
	for rev.Next() {
		e := rev.Edge()
		fmt.Printf("    <- %d  rel=%s  valid [%s .. %s]\n", e.Source, relationLabel(reg, e.Relation),
			validTime(e.ValidFrom).Format(time.DateOnly),
			validToLabel(e.ValidTo))
	}
	if err := rev.Err(); err != nil {
		_ = rev.Close()
		return err
	}
	return rev.Close()
}

func validToLabel(v int64) string {
	if v == core.CurrentValidTo {
		return "current"
	}
	return validTime(v).Format(time.DateOnly)
}

// validTime converts a valid-time value (Unix seconds, see core) to UTC.
func validTime(v int64) time.Time {
	return time.Unix(v, 0).UTC()
}
