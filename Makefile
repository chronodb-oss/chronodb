.PHONY: build test lint bench bench-revisions sift sift-docker sift-sweep cohere-wikipedia proto proto-go proto-python proto-check proto-install server clean verify verify-pr verify-nightly verify-release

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

# Search quality and speed while facts keep changing (about 10 minutes, no dataset needed)
bench-revisions:
	@mkdir -p tmp
	go build -o tmp/revisions ./bench/revisions
	./tmp/revisions

# SIFT1M ingestion, snapshot, recall, and temporal benchmark (requires data/sift1m/*.fvecs)
sift:
	go run ./bench/sift -data ./datasets/sift -float

# SIFT1M ingestion targeting the Docker chronodb volume used by chrono-deploy.
# This writes the Badger DB into ../chrono-deploy/data so the chronodb container
# (configured with --db /data and a ./data:/data volume) can serve it.
sift-docker:
	mkdir -p ../chrono-deploy/data
	go run ./bench/sift -data ./datasets/sift -float -workdir ../chrono-deploy/data -keep-workdir

# Full SIFT sweep: ef_construction 64, 128, 200 (three full ~18–50m runs; writes bench/sift/results/runs/*.json)
sift-sweep:
	@chmod +x ./bench/sift/sweep.sh
	./bench/sift/sweep.sh ./datasets/sift

# Cohere Wikipedia time-travel demo (downloads English shard, ingests 50k rows)
cohere-wikipedia:
	$(MAKE) -C examples/cohere-wikipedia run

# Generated stubs (Go and Python) are checked in. Generator versions are pinned so that a
# regeneration changes only what the .proto changed. Bump them here, then run `make proto`.
PROTO                      := proto/chronodb/v1/chronodb.proto
PROTOC_GEN_GO_VERSION      := v1.36.12
PROTOC_GEN_GO_GRPC_VERSION := v1.6.2
GRPCIO_TOOLS_VERSION       := 1.80.0
PROTO_TOOLS                := $(CURDIR)/tmp/proto-tools
PROTO_OUT                  ?= .
PYTHON                     ?= python3
GO_MODULE                  := github.com/chronodb-oss/chronodb

proto: proto-go proto-python

# Plugins are looked up in tmp/proto-tools, then PATH, then GOPATH/bin. One that is missing or
# not the pinned version is installed into tmp/proto-tools, leaving global installs alone.
proto-go:
	@command -v protoc >/dev/null || (echo "error: protoc not found. Install with 'make proto-install' (macOS/Homebrew) or from https://grpc.io/docs/protoc-installation/" && exit 1)
	@export PATH="$(PROTO_TOOLS):$$PATH:$$(go env GOPATH)/bin" GOBIN="$(PROTO_TOOLS)"; \
	[ "$$(protoc-gen-go --version 2>/dev/null)" = "protoc-gen-go $(PROTOC_GEN_GO_VERSION)" ] || \
		go install google.golang.org/protobuf/cmd/protoc-gen-go@$(PROTOC_GEN_GO_VERSION) || exit 1; \
	[ "$$(protoc-gen-go-grpc --version 2>/dev/null)" = "protoc-gen-go-grpc $(PROTOC_GEN_GO_GRPC_VERSION:v%=%)" ] || \
		go install google.golang.org/grpc/cmd/protoc-gen-go-grpc@$(PROTOC_GEN_GO_GRPC_VERSION) || exit 1; \
	set -x; protoc -I=. \
		--go_out=$(PROTO_OUT) --go_opt=module=$(GO_MODULE) \
		--go-grpc_out=$(PROTO_OUT) --go-grpc_opt=module=$(GO_MODULE) \
		$(PROTO)

# Uses $(PYTHON) if it already has the pinned grpcio-tools, otherwise a private virtualenv.
proto-python:
	@py="$(PYTHON)"; \
	if ! $$py -c 'import importlib.metadata as m, sys; sys.exit(m.version("grpcio-tools") != "$(GRPCIO_TOOLS_VERSION)")' 2>/dev/null; then \
		py="$(PROTO_TOOLS)/venv-$(GRPCIO_TOOLS_VERSION)/bin/python"; \
		if [ ! -x "$$py" ] || ! "$$py" -c 'import grpc_tools' 2>/dev/null; then \
			$(PYTHON) -m venv "$(PROTO_TOOLS)/venv-$(GRPCIO_TOOLS_VERSION)" && \
			"$$py" -m pip install --quiet "grpcio-tools==$(GRPCIO_TOOLS_VERSION)" || exit 1; \
		fi; \
	fi; \
	set -x; "$$py" -m grpc_tools.protoc -I=. --python_out=$(PROTO_OUT) --grpc_python_out=$(PROTO_OUT) $(PROTO)

# Fails if the checked-in stubs do not match the .proto. Go files are compared without the
# header line that records the local protoc version.
proto-check:
	@out="$$(mktemp -d)" && \
	$(MAKE) --no-print-directory proto PROTO_OUT="$$out" && \
	diff -r -I '^//.*protoc  *v' gen/go/chronodb/v1 "$$out/gen/go/chronodb/v1" && \
	diff proto/chronodb/v1/chronodb_pb2.py "$$out/proto/chronodb/v1/chronodb_pb2.py" && \
	diff proto/chronodb/v1/chronodb_pb2_grpc.py "$$out/proto/chronodb/v1/chronodb_pb2_grpc.py" && \
	echo "stubs match $(PROTO)"

proto-install:
	@command -v brew >/dev/null || (echo "error: Homebrew not found. Install protoc manually: https://grpc.io/docs/protoc-installation/" && exit 1)
	brew install protobuf

server:
	go run ./cmd/chronod --db $(DB) --addr $(ADDR)

clean:
	rm -rf tmp/ coverage.out
	go clean -testcache
