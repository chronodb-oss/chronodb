# Contributing

Thanks for helping with ChronoDB.

## Development

Requires Go **1.26.12+** (see `go.mod`).

```bash
git clone <this-repo>
cd chronodb
make build
make test
make lint          # golangci-lint
make verify-pr     # production gates (PR tier)
```

CI runs race tests, `./verify/run.sh pr`, golangci-lint, and govulncheck.

## Pull requests

1. Branch from `main`.
2. Keep changes focused; include tests for behavioral changes.
3. Run `make verify-pr` (or rely on CI) before requesting review.
4. Do not commit datasets, `chronodb-data/`, or secrets.

## Design notes

The [paper](docs/paper/chronodb.md) explains the design. Its raw benchmark results are in [docs/paper/data](docs/paper/data).

The paper's PDF and figures come from `python3 docs/paper/build.py`, and the README images from `python3 docs/img/build.py`. Edit the scripts, not the output.

## License

By contributing, you agree that your contributions are licensed under the Apache License 2.0 (see `LICENSE`).
