# Performance

_Snapshots measured on a 10-core Apple M1 Pro (macOS, AC power). Absolute timings vary by CPU, load, Go release, and build-cache state; treat these as directional snapshots, not specifications._

## Development-Loop Benchmarks (2026-12-08)

[`benchmarks/devloop.sh`](../benchmarks/devloop.sh) measures gomutants's full default **28-mutator** catalog across the four inner-loop workflows on both an in-repo package (`./internal/mutator`) and a pinned real-world Go project (`spf13/cobra v1.10.2`, ~6.1k LOC). Generated output lives in [`benchmarks/devloop-results.md`](../benchmarks/devloop-results.md).

| Target | Cold full run | PR diff (`--changed-since HEAD`) | Single mutant (`--run-mutant-id`) | Warm cached rerun |
|---|---:|---:|---:|---:|
| `spf13/cobra v1.10.2` (2,514 mutants) | 427.3 s | **4.23 ± 0.03 s** (**101×**) | **2.95 ± 0.02 s** (**145×**) | **1.14 ± 0.01 s** (**375×**) |
| `./internal/mutator` (609 mutants) | 65.2 s | **2.10 ± 0.06 s** (**31×**) | **1.74 ± 0.01 s** (**38×**) | **0.64 ± 0.01 s** (**102×**) |

- **Coverage-profile memoization** drops `spf13/cobra`'s unchanged warm rerun to **1.14 s** (down from 2.73 s in the `v0.2.2` study below, despite growing from 1,706 to 2,514 mutants).
- **In CI**, [`.github/workflows/mutation.yml`](../.github/workflows/mutation.yml) gates gomutants's own multi-package PRs at 100% efficacy and coverage with `--changed-since` in **2m 45s** ([example PR run](https://github.com/gomutants/gomutants/actions/runs/48111920801)), compared to **68+ min** for the full-tree post-merge run.

To reproduce on your machine:

```bash
bash benchmarks/devloop.sh               # in-repo + spf13/cobra
SKIP_EXTERNAL=1 bash benchmarks/devloop.sh  # offline, in-repo only
```

## Current Three-Tool Harness (2026-08-10)

The maintained benchmark harness lives under [`benchmarks/`](../benchmarks/README.md) and generates [`benchmarks/results.md`](../benchmarks/results.md). It compares `gomutants` (`v0.6.0-rc1`) against `gremlins v0.6.0` and `mutago v2.8.1` inside an isolated `go 1.25.7` module (pinned Gremlins v0.6.0 panics on Go 1.26.x; Gooze v1.0.1 does not compile). All runs use 10 workers, `--cache=off`, 3 Hyperfine runs + warmup, and Mutago's `--coverage --per-test`.

| Scenario | gomutants | Gremlins 0.6.0 | Mutago 2.8.1 | Mutants (g / G / M) |
|---|---:|---:|---:|---:|
| `testdata/simple`, default catalogs¹ | 11.01 ± 0.06 s | **4.27 ± 0.15 s** | 11.33 ± 1.90 s | 68 / 20 / 63 |
| `testdata/simple`, matched 4 operators | 4.25 ± 0.06 s | **3.95 ± 0.03 s** | 4.06 ± 0.04 s | 18 / 19 / 18 |
| `internal/mutator`, matched 4 operators | **14.22 ± 0.13 s** | 23.16 ± 0.25 s | 22.22 ± 7.94 s | 84 / 89 / 71 |

¹ Default catalogs run different workloads and measure out-of-the-box wait time rather than equal throughput.

- On the medium matched target (`internal/mutator`), gomutants was **1.63× faster** than Gremlins and **1.56× faster** than Mutago in wall time (**173 ms** per tested mutant vs **260 ms** and **313 ms**).
- On the tiny matched fixture, all three finished within ~8%.

To reproduce on your machine:

```bash
bash benchmarks/install-tools.sh
bash benchmarks/run.sh
```

See [`benchmarks/results.md`](../benchmarks/results.md) for full outcome breakdowns and caveats.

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
⁴ `./tsdb/{chunkenc,index,chunks,record}`; Gremlins accepts one target at a time, so its row sums 4 per-subpackage invocations.
⁵ Go 1.26.3 steady-state median after Go build cache warmed (sequential 1.25.7 median was 1272 s with cold Go build cache).

### Warm-Cache Reruns (Full Out-of-the-Box Workload)

Unchanged-tree reruns with `--cache` enabled (Gremlins has no persistent verdict cache). Editing a package's source or tests invalidates that package's cached verdicts.

| Target | Cold OOB (single run) | Warm rerun (3× mean) | Speedup |
|---|---:|---:|---:|
| `./testdata/simple` | 21.3 s | 6.2 s | ~3.5× |
| `google/uuid` | 77.4 s | 3.2 s | ~24× |
| `spf13/cobra` (`.`) | 410.2 s | **2.7 s** | **~150×** |
| `szhekpisov/diffyml` | 642 s | **2.9 s** | **~225×** |
| `prometheus/model/labels` | 342.4 s | **2.8 s** | **~120×** |
| `prometheus` tsdb-4 | 2768 s (~46 min) | **19.0 s** | **~145×** |

### Key Takeaways & Caveats

- **Setup amortization drives cold ordering:** On tiny packages (`testdata/simple`, `uuid`), gomutants's one-time coverage, baseline, and per-test map setup is noticeable. On medium single-package targets (`cobra`, `diffyml`, `model/labels`), per-test routing and reusing compiled test binaries make gomutants **1.55–1.78× faster** cold.
- **Adaptive per-mutant timeouts prevent contention cliffs:** On fast suites under 10-worker contention, Gremlins's fixed `--timeout-coefficient=20` timed out 26% (`uuid`), 31% (`diffyml`), and 70% (`testdata/simple`) of mutants, plus 196 mutants on `tsdb-4`. gomutants's per-test adaptive deadlines eliminated nearly all of those false timeouts.
- **Go 1.25.7 vs 1.26.3:** Identical mutant discovery and wall times within run noise on `uuid` (+0.2%) and `cobra` (+0.5%); a real +7.3% slowdown on regex-heavy `prometheus/model/labels` (89.8 s → 96.4 s) with identical mutant outcomes. Gremlins v0.6.0 fails/produces zero mutants under Go 1.26.x.
- **Methodology limits:** Cold OOB runs on large targets (`cobra`, `diffyml`, `model/labels`, `tsdb-4`) were single runs (6–46 min each) and include cold Go build-cache noise; matched cold runs were 3-run medians (or Hyperfine 3+1 on `uuid` and `testdata/simple`). `NOT COVERED` counts also differ between tools because gomutants tracks per-test coverage whereas Gremlins uses package-level filtering.
