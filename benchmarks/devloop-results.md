# Development-Loop Benchmark Results

_Generated: 2026-12-08_

| | |
|---|---|
| Host | Darwin arm64 |
| CPU | Apple M1 Pro |
| Go | go1.27.3 darwin/arm64 |
| gomutants | gomutants v0.7.5-0.20261208171211-7db8524d93aa+dirty (commit: 7db8524d93aad9703c11617f7a06e00626d6b40a, built: 2026-12-08T17:12:11Z) |
| workers | 10 |
| hyperfine runs (warm / PR / single) | 3 |

Measures gomutants's full default 28-mutator catalog across the four inner-loop workflows using `benchmarks/devloop.sh`.

### gomutants ./internal/mutator (in-repo)

| Mode | Wall time | Speedup vs cold | Mutants in scope |
|---|---:|---:|---:|
| Cold full run (default 28 mutators) | 65.23 s (1 run) | 1.0× | 609 (571 tested) |
| PR diff (`--changed-since HEAD`, 1-line edit in `numeric_literal.go`) | **2.10 ± 0.06 s** | **31.0×** | 9 (9 tested) |
| Single-mutant verify (`--run-mutant-id`) | **1.74 ± 0.01 s** | **37.5×** | 1 |
| Warm cached rerun (unchanged tree) | **0.64 ± 0.01 s** | **101.9×** | 609 (all cached) |

### spf13/cobra v1.10.2 (root package, ~6.1k LOC)

| Mode | Wall time | Speedup vs cold | Mutants in scope |
|---|---:|---:|---:|
| Cold full run (default 28 mutators) | 427.32 s (1 run) | 1.0× | 2514 (2154 tested) |
| PR diff (`--changed-since HEAD`, 1-line edit in `command.go`) | **4.23 ± 0.03 s** | **101.0×** | 5 (5 tested) |
| Single-mutant verify (`--run-mutant-id`) | **2.95 ± 0.02 s** | **144.8×** | 1 |
| Warm cached rerun (unchanged tree) | **1.14 ± 0.01 s** | **374.7×** | 2514 (all cached) |

## What this measures

- **Cold full run:** First-time mutation run with empty cache (`--cache` primed on this run).
- **PR diff (`--changed-since HEAD`):** Cold (`--cache=off`) run scoped to a 1-line edit in one function — what runs in CI on a PR or locally before a commit.
- **Single-mutant verify (`--run-mutant-id`):** Bypasses the cached verdict for one mutant, runs its covering tests, and writes the fresh verdict back to the cache.
- **Warm cached rerun:** Unchanged working tree with default cache enabled (including memoized coverage profile).
