# Run from repo root: make -C examples/cohere-wikipedia run
# Or from this directory: make run

REPO_ROOT := $(abspath ../..)
HERE := $(patsubst %/,%,$(dir $(abspath $(lastword $(MAKEFILE_LIST)))))
VENV_PY := $(HERE)/.venv/bin/python
# Prefer ./.venv when present (override: make py-install PYTHON=python3)
ifeq ($(wildcard $(VENV_PY)),$(VENV_PY))
PYTHON := $(VENV_PY)
else
PYTHON ?= python3
endif

DATA_URL ?= https://huggingface.co/datasets/Cohere/wikipedia-2023-11-embed-multilingual-v3/resolve/main/en/0000.parquet
ADDR ?= localhost:50051
N ?= 50000
STRESS_DATA ?= datasets/0000.parquet

.PHONY: download run clean py-install py-proto py-loader py-demo py-stress py-stress-latency py-stress-with-latency py-all

# download:
# 	mkdir -p datasets
# 	curl -fL -o datasets/0000.parquet "$(DATA_URL)"

run:
	cd $(REPO_ROOT) && go run ./examples/cohere-wikipedia -data examples/cohere-wikipedia/datasets/0000.parquet -n $(N)

# Python client (requires chronod on $(ADDR); start from repo root: make server)
py-install:
	$(PYTHON) -m pip install -r requirements.txt

py-proto:
	cd $(REPO_ROOT) && $(PYTHON) -m grpc_tools.protoc \
		-I. \
		--python_out=. \
		--grpc_python_out=. \
		proto/chronodb/v1/chronodb.proto

py-loader:
	cd $(CURDIR) && PYTHONPATH=$(REPO_ROOT) $(PYTHON) loader.py --data datasets/0000.parquet --addr $(ADDR) --n $(N)

py-demo:
	cd $(CURDIR) && PYTHONPATH=$(REPO_ROOT) $(PYTHON) demo_client.py --data datasets/0000.parquet --addr $(ADDR)

py-stress:
	cd $(CURDIR) && PYTHONPATH=$(REPO_ROOT) $(PYTHON) temporal_stress_tests.py --addr $(ADDR) --data $(STRESS_DATA)

py-stress-latency:
	cd $(CURDIR) && PYTHONPATH=$(REPO_ROOT) $(PYTHON) temporal_stress_tests.py --addr $(ADDR) --data $(STRESS_DATA) --latency-report

py-stress-with-latency:
	cd $(CURDIR) && PYTHONPATH=$(REPO_ROOT) CHRONODB_STRESS_LATENCY=1 $(PYTHON) temporal_stress_tests.py --addr $(ADDR) --data $(STRESS_DATA)


# Regenerate stubs, ingest parquet, then run temporal demo (server must already be running)
py-all: py-proto py-loader py-demo

clean:
	rm -rf tmp/showcase-db
