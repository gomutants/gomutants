# Performance

_Snapshots measured on a 10-core Apple M1 Pro (macOS, AC power, `go1.27.3 darwin/arm64`). Absolute timings vary by CPU, load, Go release, and build-cache state; treat these as directional snapshots, not specifications._

## Eight-Tool Competitive Benchmark (2026-12-09)

The maintained benchmark suite under [`benchmarks/`](../benchmarks/README.md) compares `gomutants` against all **7 active Go mutation-testing competitors** — **Gremlins v0.8.0** (`--test-selection --map-workers`), **Mutago v2.10.46** (`--coverage --per-test`), **Gooze v1.8.0** (`--workspace overlay --go-cache shared -p 10`), **Ooze v0.2.0** (`ooze.Parallel()`), **avito-tech/go-mutesting** (sequential, `W=1`), **gomu v0.3.0** (`--workers 10`), and **turango** (`-mutatescope=impact -mutateparallel=10`) — across 5 tracks and 147 recorded measurements ([`benchmarks/results.md`](../benchmarks/results.md)).

### Cold Engine Comparison — Matched Arithmetic + Comparison Core (10 workers, cache off)

| Tool | `testdata/simple` (s) | `./internal/mutator` (s) | `google/uuid v1.6.0` (s) | `uuid` ms / tested | `uuid` Timeouts |
|---|---:|---:|---:|---:|---:|
| **gomutants** | 1.83 ± 0.02 (17m) | 6.07 ± 0.03 (68m) | **7.23 ± 0.05** (100m) | **72** | **0** |
| Mutago v2.10.46¹ | 1.80 ± 0.03 (17m) | **4.94 ± 0.10** (68m) | 11.50 ± 0.59 (99m) | 116 | 0 |
| Gremlins v0.8.0 | **1.46 ± 0.02** (17m) | 5.42 ± 0.03 (68m) | 20.75 ± 0.07 (94m) | 221 | 2 |
| turango | 8.44 ± 0.09 (19m) | 59.34 ± 0.43 (94m) | 51.93 ± 3.86 (171m) | 304 | 0 |
| go-mutesting (Avito, W=1) | 1.80 ± 0.03 (9m) | 9.21 ± 0.05 (29m) | 75.82 ± 0.23 (46m) | 1,648 | 0 |
| Gooze v1.8.0² | 2.23 ± 0.02 (44m) | 13.32 ± 0.11 (242m) | 139.97 (352m) | 398 | 10 |
| Ooze v0.2.0 | 1.65 ± 0.05 (17m) | 9.46 ± 0.24 (79m) | 608.58 (110m) | 5,533 | 0³ |
| gomu v0.3.0⁴ | 3.53 ± 0.03 (82m) | 116.32 (781m) | 698.35 (1,739m) | 402 | 37 |

¹ Matched tracks pass `skip_without_test: false` to Mutago v2.10.46 so it tests all package files (its default skips files without a `<name>_test.go` companion).
² Gooze's `--mutagens arithmetic,comparison` emits all 5 replacement comparisons per site (~3.3× more mutants). On timeout-free `./internal/mutator` it averaged **55 ms/tested**; on `uuid` its fixed 120s timeout stalled on 10 mutants.
³ Ooze has no per-mutant timeout and inherits `go test`'s 10-minute default; on `uuid` its 14-operator parity run (`uuid-ooze14`) hit the 15-minute cap (`>900s`) vs. `gomutants` at **65.47 s** (1,023 tested, **64 ms/tested**).
⁴ `gomu v0.3.0` has no CLI mutator filter flag; numbers shown are its default 18-mutator catalog.

### Cold Full Run — Out-of-the-Box Default Catalogs (`spf13/cobra v1.10.2`, 10 workers, cache off)

| Tool | Wall (s) | Tested Mutants | ms / tested | Notes |
|---|---:|---:|---:|---|
| **gomutants** (28 mutators) | 422.68 | **2,154** | 196 | Adaptive per-test timeouts, 2 GiB RSS cap |
| Mutago v2.10.46 (33 mutators) | 326.69 | 2,129 | **153** | Fastest cold default scan on `cobra` |
| Gooze v1.8.0 (9 mutators) | **297.32** | 1,369 | 217 | Smaller default catalog (omits branch/stmt/loop) |
| Gremlins v0.8.0 (5 mutators) | 429.60 | 415 | 1,035 | 5.2× fewer tested mutants in slightly more time |
| go-mutesting (Avito, W=1) | >900 (capped) | — | — | Sequential (`W=1`) |
| Ooze / gomu / turango | error | — | — | See caveats in [`benchmarks/results.md`](../benchmarks/results.md) |

### Cross-Tool Developer-Loop Comparison (`spf13/cobra v1.10.2`, 10 workers)

| Tool | Cold Full (s) | PR Diff (1-line commit) | Warm Cache (unchanged) | Warm Cache (1-file edit) | Single Mutant Verify |
|---|---:|---:|---:|---:|---:|
| **gomutants** | 422.68 | 4.28 ± 0.03 s (5m) | 1.15 ± 0.01 s (**368×**) | 438.93 s¹ | 2.90 ± 0.01 s (**146×**) |
| Gremlins v0.8.0 | 429.60 | 2.95 ± 0.01 s (1m) | — | — | **1.72 ± 0.01 s** |
| Mutago v2.10.46 | 326.69 | 3.26 ± 0.03 s (4m) | — | — | 2.99 ± 0.03 s |
| Gooze v1.8.0 | 297.32 | **2.28 ± 0.01 s** (2m) | **0.62 ± 0.00 s** | **323.54 s** | — |
| Ooze / go-mutesting / turango | >900s / err | — | — | — | — |

¹ `gomutants` uses package-scoped sound cache invalidation so cross-file edits within a package never replay stale `KILLED` verdicts (use `--changed-since` during active editing for **4.28 s** feedback).

### Concurrency Scaling & Peak Memory (`./internal/mutator`, matched-core)

| Tool | W=1 (s) | W=4 (s) | W=10 (s) | Speedup (W=1→10) | Peak RSS (MiB) |
|---|---:|---:|---:|---:|---:|
| **gomutants** | 31.65 | 8.95 | 6.54 | **4.84×** | 144.3 |
| Mutago v2.10.46 | 17.22 | 6.51 | **5.02** | 3.43× | 145.3 |
| Gremlins v0.8.0 | 25.63 | 7.42 | 5.64 | 4.55× | 141.5 |
| Ooze v0.2.0 | 43.09 | 12.78 | 9.54 | 4.52× | 127.1 |
| Gooze v1.8.0 | 76.82 | 22.70 | 13.61 | **5.65×** | **1,033.0** |
| go-mutesting (Avito) | 9.26 | — | — | 1.00× (seq) | 244.9 |
| turango | 95.88 | 62.29 | 59.01 | 1.62×¹ | **126.3** |
| gomu v0.3.0 (defaults) | 411.57 | 135.11 | 114.68 | 3.59× | **1,033.0** |

¹ `turango` parallelizes at the file level (`-mutateparallel`), capping speedup when one large file dominates a package.

### Key Takeaways

- **Adaptive per-test timeouts win on real suites with infinite-loop mutants:** On timeout-free `internal/mutator`, `Mutago v2.10.46` (`4.94 s`) and `Gremlins v0.8.0` (`5.42 s`, now with `--test-selection`) edged out `gomutants` (`6.07 s`) cold. On `google/uuid`, however, `gomutants`'s adaptive per-test timeouts finished in **7.23 s** — **1.59× faster** than Mutago, **2.87× faster** than Gremlins, **7.18× faster** than turango, **10.5× faster** than sequential `go-mutesting`, **19.4× faster** than Gooze, and **84× faster** than Ooze.
- **Full end-to-end developer loop in one tool:** `gomutants` is the only tool combining sub-5s PR diffs (**4.28 s** on `cobra`), sub-2s warm cached reruns (**1.15 s**), single-mutant verification with cache write-back (**2.90 s**), and low memory (**144 MiB** RSS with a 2 GiB process-group cap). `Gremlins` and `Mutago` have no persistent verdict cache; `Gooze` has no single-mutant verification and spiked to **1,033 MiB** RSS; `gomu v0.3.0` also spiked to **1,033 MiB** on `mutator` and triggered host OOM reboots on `cobra`.
- **In CI**, [`.github/workflows/mutation.yml`](../.github/workflows/mutation.yml) gates gomutants's own multi-package PRs at 100% efficacy and coverage with `--changed-since` in **2m 45s** ([example PR run](https://github.com/gomutants/gomutants/actions/runs/48111920801)), compared to **68+ min** for the full-tree post-merge run.

To reproduce on your machine:

```bash
bash benchmarks/install-tools.sh
bash benchmarks/preflight.sh
bash benchmarks/run.sh                # Tracks A, B, D, E
bash benchmarks/devloop-compare.sh    # Track C (cross-tool dev loop)
```

See [`benchmarks/results.md`](../benchmarks/results.md) for all 147 measurements, full status breakdowns, and methodology caveats, and [`benchmarks/devloop-results.md`](../benchmarks/devloop-results.md) for the standalone `gomutants` dev-loop harness.

---

## Historical Real-World Study (2026-05-12, `v0.2.2`)

A broader cold + warm-cache study measured `gomutants v0.2.2` against `gremlins v0.6.0` across six targets (10 workers, `GOTOOLCHAIN=go1.25.7` unless noted, `--cache=off` for cold rows).

> **Note:** At `v0.2.2`, gomutants had 16 default operators (now 28) and re-ran `go test -coverprofile` on every warm run. Coverage-profile memoization has since been implemented (see [`how-it-works.md`](how-it-works.md#incremental-cache)), making unchanged warm reruns faster than the `v0.2.2` numbers below.

### Cold Engine Comparison (Matched 5 Operators)

Both tools ran Gremlins's 5 default operators (`ARITHMETIC_BASE`, `CONDITIONALS_BOUNDARY`, `CONDITIONALS_NEGATION`, `INCREMENT_DECREMENT`, `INVERT_NEGATIVES`) with `--timeout-coefficient=20` (50 on `testdata/simple` where Gremlins timed out 70% of mutants at 20).

| Target (pinned commit) | LOC / pkgs | Gremlins wall | gomutants wall | Speedup | Timeouts (G / g) |
|---|---:|---:|---:|---:|---:|
| `./testdata/simple` | ~70 / 1 | **7.5 s**¹ | 14.3 s | 0.53× | 14² / **0** |
| `google/uuid` (`2d3c2a9`) | ~2.3k / 1 | **27.5 s** | 29.7 s | 0.93× | 32 / **3** |
| `spf13/cobra` (`.`, `ad460ea`) | ~6.1k / 1 | 129.1 s | **72.6 s** | **1.78×** | 1 / **0** |
| `szhekpisov/diffyml` (`1367f6d`, Go 1.26.3) | ~8.0k / 1 | 317 s³ | **182 s** | **1.74×** | 253 / **0** |
| `prometheus/model/labels` (`ecab2f4`) | ~4.0k / 1 | 139.0 s | **89.8 s** | **1.55×** | 2 / 3 |
| `prometheus` tsdb-4⁴ (`ecab2f4`) | ~24k / 4 | 951 s | **855 s**⁵ | 1.11× | 196 / **45** |

¹ At `--timeout-coefficient=50` (4.95 s at coef=20, but 14/20 mutants timed out).
² At `--timeout-coefficient=20`.
³ Locally built `gremlins dev` (released v0.6.0 produces zero mutants on Go 1.26.x).
⁴ `./tsdb/{chunkenc,index,chunks,record}`; Gremlins v0.6.0 accepted one target at a time, so its row sums 4 per-subpackage invocations.
⁵ Go 1.26.3 steady-state median after Go build cache warmed (sequential 1.25.7 median was 1272 s with cold Go build cache).

### Warm-Cache Reruns (Full Out-of-the-Box Workload)

| Target | Cold OOB (single run) | Warm rerun (3× mean) | Speedup |
|---|---:|---:|---:|
| `./testdata/simple` | 21.3 s | 6.2 s | ~3.5× |
| `google/uuid` | 77.4 s | 3.2 s | ~24× |
| `spf13/cobra` (`.`) | 410.2 s | **2.7 s** | **~150×** |
| `szhekpisov/diffyml` | 642 s | **2.9 s** | **~225×** |
| `prometheus/model/labels` | 342.4 s | **2.8 s** | **~120×** |
| `prometheus` tsdb-4 | 2768 s (~46 min) | **19.0 s** | **~145×** |
