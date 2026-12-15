# Production verification

Gates that must pass before ChronoDB is production-ready. Thresholds target ~1M vectors (see `thresholds.env`).

## Quick start

```bash
./verify/run.sh pr        # CI / pull-request tier (must be green)
./verify/run.sh nightly   # longer gates (delete cost, crash loops, SIFT)
./verify/run.sh release   # full set including upgrade drill
./verify/run.sh all       # every check; known failures are reported as XFAIL
```

`known-failures.txt` lists gate IDs that still fail on purpose. A check that fails and is listed counts as XFAIL (allowed). A listed check that starts passing is an XPASS and fails the run until you remove it from the list — that is how each phase closes a gate.

## Adding a check

1. Drop an executable script in `verify/checks/` named `NN-name.sh` (two-digit prefix = order).
2. Have it `source` `verify/lib.sh` and call `gate_start ID`, then `gate_pass` / `gate_fail "reason"`.
3. Tag the check with `# tier: pr|nightly|release` near the top (default: `pr`).
4. If it is expected to fail until a later phase, add the gate ID to `known-failures.txt`.

Go gate tests live next to the code they cover (`*_gate_test.go`) and skip unless `CHRONODB_GATES=1`.

## Tiers

| Tier | What runs | When |
|------|-----------|------|
| `pr` | unit/build/gofmt + fast gates that must already pass | every PR / CI |
| `nightly` | `pr` + delete cost, crash loops, closed-fraction, search parallel, shutdown under load, SIFT recall | scheduled / local |
| `release` | `nightly` + upgrade/reopen drill | before go-live |
| `all` | every check | local debugging |

SIFT1M (`43-sift-recall.sh`) needs `datasets/sift/*.fvecs`. To reuse a prior run:

```bash
CHRONODB_SIFT_RESULTS=/path/to/results.json ./verify/run.sh nightly
```

## Invariants

Several checks call the Go helper that asserts after each scenario:

- every stored edge is in the vector index (and vice versa)
- each edge has exactly one `g:` / `r:` / `t:` / `c:` key
- no graph key points at a missing edge
