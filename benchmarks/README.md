# Performance Benchmarks

Reproducible, multi-track benchmark harnesses comparing `gomutants` against all **7 active Go mutation-testing competitors**:

| Tool | Pinned Version | Notes |
|---|---|---|
| **gomutants** | Repo `HEAD` | Rebuilt fresh from source before every run |
| **Gremlins** | `github.com/go-gremlins/gremlins@v0.8.0` | Runs with `--test-selection --map-workers` |
| **Mutago** | `github.com/quality-gates/mutago/v2@v2.10.46` | Runs with `--coverage --per-test` (`skip_without_test: false` in matched/scaling/dev-loop) |
| **Gooze** | `gooze.dev/pkg/gooze@v1.8.0` | Runs with `--workspace overlay --go-cache shared -p $WORKERS --no-update-check` |
| **Ooze** | `github.com/gtramontina/ooze@v0.2.0` | Injected `//go:build mutation` test with `ooze.Parallel()` + `go test -parallel $WORKERS` |
| **go-mutesting (Avito)** | `github.com/avito-tech/go-mutesting@9ce5f731e321` | Sequential (`W=1`; no native `--workers` flag) |
| **gomu** | `github.com/sivchari/gomu@v0.3.0` | Runs with `--workers $WORKERS --fail-on-gate=false` (no CLI mutator filter flag) |
| **turango** | `github.com/jh125486/turango@0c9184696f89` | Runs with `-mutate=. -mutatescope=impact -mutateparallel=$WORKERS` |

## Harness Components

- **`benchmarks/install-tools.sh`** — installs all pinned competitor binaries into `benchmarks/bin/`, pre-fetches `ooze@v0.2.0` + transitive dependencies into `benchmarks/out/ooze-seed/`, and clones pinned external targets (`google/uuid v1.6.0`, `spf13/cobra v1.10.2`) into `benchmarks/out/repos/`.
- **`benchmarks/preflight.sh`** — runs isolated default + `matched-core` smoke tests across all 8 tools, verifies clean working trees, and emits `benchmarks/out/preflight.json`.
- **`benchmarks/adapters/*.sh`** — uniform per-tool adapters (`adapter_available`, `adapter_version`, `adapter_supports`, `adapter_effective_workers`, `adapter_prepare`, `adapter_cmd`, `adapter_parse`).
- **`benchmarks/run.sh`** — drives **Track A** (Cold Matched), **Track B** (Cold Defaults), **Track D** (Concurrency Scaling `W = 1, 2, 4, 10`), and **Track E** (Peak RSS, CPU, and Default-Timeout Sensitivity).
- **`benchmarks/devloop-compare.sh`** — drives **Track C** (Cross-Tool Developer Loop: PR Diff, Warm Cache unchanged, Warm Cache 1-file edit, and Single-Mutant Verification).
- **`benchmarks/devloop.sh`** — fast `gomutants`-only 4-mode inner-loop regression harness (`benchmarks/devloop-results.md`).
- **`benchmarks/summarize.py`** — aggregates `preflight.json` + all `*.record.json` files, checks status-count invariants, flags matched-mode count divergences and high timeout rates, and emits [`results.md`](results.md), `out/results.json`, and `out/results.csv`.

## Prerequisites

```bash
# Install pinned competitors + pre-fetch ooze deps + clone uuid & cobra:
bash benchmarks/install-tools.sh

# Verify every tool builds, runs cleanly, and leaves a clean tree:
bash benchmarks/preflight.sh
```

Requires `go`, `git`, `hyperfine`, `jq`, and `python3` (stdlib only).

## Running

```bash
# Full multi-track comparison (Tracks A, B, D, E):
bash benchmarks/run.sh

# Cross-tool developer-loop comparison (Track C):
bash benchmarks/devloop-compare.sh

# Re-render results.md / results.json / results.csv without re-running:
bash benchmarks/run.sh --summarize-only
```

### Common Selectors

```bash
# Offline mode (skips external uuid & cobra repos):
SKIP_EXTERNAL=1 bash benchmarks/run.sh
SKIP_EXTERNAL=1 bash benchmarks/devloop-compare.sh

# Subset of tools, tracks, targets, or repetitions:
TOOLS=gomutants,gremlins,mutago,gooze \
TRACKS=cold-matched,scaling \
TARGETS=small,mutator \
WORKERS=10 RUNS=3 TIMEOUT_COEF=15 MAX_RUN_SEC=900 \
bash benchmarks/run.sh
```

## Benchmark Tracks & Targets

| Track | What It Measures | Targets |
|---|---|---|
| **A — Cold Matched** | Pure engine throughput (`cache=off`): tight 4-op (`matched4`), universal arithmetic+comparison (`matched-core`), and 14-op Ooze parity (`ooze14`) | `small`, `mutator`, `uuid` |
| **B — Cold Defaults** | Out-of-the-box wait time with each tool's default catalog and strongest native flags (`cache=off`) | `small`, `mutator`, `uuid`, `multipkg`, `cobra` |
| **C — Dev Loop** | PR commit diff (`1-line edit`), warm unchanged cache, warm 1-file edit cache, and single-mutant verification | `mutator`, `cobra` |
| **D — Scaling** | Worker sweep `W = 1, 2, 4, 10` (plus sequential `W=1` parity for `go-mutesting`) | `mutator` |
| **E — Resources & Timeouts** | Peak RSS (MiB) & User/Sys CPU via `/usr/bin/time`, plus default timeout vs. relaxed `coef=15` contention test | `mutator`, `small` |

## Isolation & Disk Safety

- Every tool runs inside its own isolated temporary git copy (`benchmarks/out/run-work.*`) with a sibling `TMPDIR` (outside the git root so repo-copying tools like `Ooze` and `Gremlins` never recurse into temp directories).
- `GOCACHE` is isolated under `benchmarks/out/.gocache` and auto-pruned when exceeding 1.5 GiB (and before each `cobra` tool), preventing multi-thousand-mutant runs from exhausting host disk space.
- `gomu v0.3.0` is skipped on `spf13/cobra` in Track C by default because it triggered macOS host OOM reboots on `command.go` (override with `ALLOW_UNSAFE_GOMU_COBRA=1`).
