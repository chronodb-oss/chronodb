.PHONY: build test lint bench sift sift-docker sift-sweep cohere-wikipedia proto-tools proto proto-install server clean verify verify-pr verify-nightly verify-release

DB ?= ./chronodb-data
ADDR ?= 127.0.0.1:50051

build:
	go build ./...

test:
	go test ./... -count=1 -timeout 30m

test-short:
	go test ./... -count=1 -short
lint:
	golangci-lint run ./...

verify: verify-pr

verify-pr:
	./verify/run.sh pr

verify-nightly:
	./verify/run.sh nightly

verify-release:
	./verify/run.sh release


bench:
	go test -bench=. -benchmem ./internal/storage/badger/ ./internal/engine/

# SIFT1M ingestion, snapshot, recall, and temporal benchmark (requires data/sift1m/*.fvecs)
sift:
	go run ./bench/sift -data ./datasets/sift -float true

# SIFT1M ingestion targeting the Docker chronodb volume used by chrono-deploy.
# This writes the Badger DB into ../chrono-deploy/data so the chronodb container
# (configured with --db /data and a ./data:/data volume) can serve it.
sift-docker:
	mkdir -p ../chrono-deploy/data
	go run ./bench/sift -data ./datasets/sift -float true -workdir ../chrono-deploy/data -keep-workdir

# Full SIFT sweep: ef_construction 64, 128, 200 (three full ~18–50m runs; writes bench/sift/results/runs/*.json)
sift-sweep:
	@chmod +x ./bench/sift/sweep.sh
	./bench/sift/sweep.sh ./datasets/sift

# Cohere Wikipedia time-travel demo (downloads English shard, ingests 50k rows)
cohere-wikipedia:
	$(MAKE) -C examples/cohere-wikipedia run

proto-tools:
	go install google.golang.org/protobuf/cmd/protoc-gen-go@latest
	go install google.golang.org/grpc/cmd/protoc-gen-go-grpc@latest

proto: proto-tools
	@command -v protoc >/dev/null || (echo "error: protoc not found. Install with 'make proto-install' (macOS/Homebrew) or from https://grpc.io/docs/protoc-installation/" && exit 1)
	protoc -I=. \
		--go_out=. --go_opt=module=github.com/chronodb-oss/chronodb \
		--go-grpc_out=. --go-grpc_opt=module=github.com/chronodb-oss/chronodb \
		proto/chronodb/v1/chronodb.proto

proto-install:
	@command -v brew >/dev/null || (echo "error: Homebrew not found. Install protoc manually: https://grpc.io/docs/protoc-installation/" && exit 1)
	brew install protobuf

server:
	go run ./cmd/chronod --db $(DB) --addr $(ADDR)

clean:
	rm -rf tmp/ coverage.out
	go clean -testcache
