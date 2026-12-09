# Benchmark Results: gomutants vs. Go Mutation-Testing Competitors

_Generated: 2026-12-09_

## Environment & Pinned Versions

| Component | Version / Value |
|---|---|
| Host | Darwin arm64 |
| CPU | Apple M1 Pro |
| Go Toolchain | go1.27.3 darwin/arm64 |
| gomutants | `gomutants v0.7.5-0.20261208174634-b4b54bdb56e3+dirty (commit: b4b54bdb56e3b939b9a4556d46c8354d7a73a0c7, built: 2026-12-08T17:46:34Z)` |
| Gremlins | `github.com/go-gremlins/gremlins v0.8.0` |
| Mutago | `github.com/quality-gates/mutago/v2 v2.10.46` |
| Gooze | `gooze.dev/pkg/gooze v1.8.0` |
| Ooze | `github.com/gtramontina/ooze v0.2.0` |
| go-mutesting (Avito) | `github.com/avito-tech/go-mutesting v0.0.0-20261002081621-9ce5f731e321` |
| gomu | `github.com/sivchari/gomu v0.3.0` |
| turango | `github.com/jh125486/turango v0.0.0-20260826141654-0c9184696f89` |

Raw Hyperfine JSON, normalized verdict JSONs, `/usr/bin/time` logs, `results.json`, and `results.csv` live in `benchmarks/out/` (gitignored).

## Track A: Cold Full Run — Matched Operators (Engine Throughput)

Persistent caches are disabled for all tools. Each tool runs in its strongest native execution mode (`gomutants` default per-test routing, `Gremlins --test-selection`, `Mutago --coverage --per-test`, `Gooze --go-cache shared`, `Ooze ooze.Parallel()`, `turango -mutatescope=impact`).

### T1 Tiny (`./testdata/simple`) — Tight 4-Operator Match

| Tool | W | Wall (s) | vs gomutants | Total | Killed | Lived | Not Cov | Not Viable | Timed Out | Err/Skip | Tested | ms / tested |
|---|---:|---:|---:|---:|---:|---:|---:|---:|---:|---:|---:|---:|
| **gomutants** | 10 | 1.83 ± 0.02 | 1.00× | 18 | 15 | 3 | 0 | 0 | 0 | 0 | 18 | 102 |
| Gremlins | 10 | 1.53 ± 0.01 | 1.19× faster | 18 | 15 | 3 | 0 | 0 | 0 | 0 | 18 | 85 |
| Mutago | 10 | 1.80 ± 0.05 | 1.02× faster | 18 | 15 | 3 | 0 | 0 | 0 | 0 | 18 | 100 |

### T2 Medium (`./internal/mutator`) — Tight 4-Operator Match

| Tool | W | Wall (s) | vs gomutants | Total | Killed | Lived | Not Cov | Not Viable | Timed Out | Err/Skip | Tested | ms / tested |
|---|---:|---:|---:|---:|---:|---:|---:|---:|---:|---:|---:|---:|
| **gomutants** | 10 | 6.39 ± 0.01 | 1.00× | 87 | 76 | 0 | 0 | 11 | 0 | 0 | 76 | 84 |
| Gremlins | 10 | 5.69 ± 0.05 | 1.12× faster | 81 | 70 | 0 | 0 | 11 | 0 | 0 | 70 | 81 |
| Mutago | 10 | 4.99 ± 0.06 | 1.28× faster | 70 | 70 | 0 | 0 | 0 | 0 | 0 | 70 | 71 |

### T2b Medium (`google/uuid v1.6.0`) — Tight 4-Operator Match

| Tool | W | Wall (s) | vs gomutants | Total | Killed | Lived | Not Cov | Not Viable | Timed Out | Err/Skip | Tested | ms / tested |
|---|---:|---:|---:|---:|---:|---:|---:|---:|---:|---:|---:|---:|
| **gomutants** | 10 | 7.73 ± 0.09 | 1.00× | 118 | 89 | 17 | 12 | 0 | 0 | 0 | 106 | 73 |
| Gremlins | 10 | 20.77 ± 0.05 | 2.69× slower | 113 | 78 | 18 | 15 | 0 | 2 | 0 | 96 | 216 |
| Mutago | 10 | 11.85 ± 0.02 | 1.53× slower | 110 | 86 | 15 | 9 | 0 | 0 | 0 | 101 | 117 |

### T1 Tiny (`./testdata/simple`) — Universal Arithmetic + Comparison Core

| Tool | W | Wall (s) | vs gomutants | Total | Killed | Lived | Not Cov | Not Viable | Timed Out | Err/Skip | Tested | ms / tested |
|---|---:|---:|---:|---:|---:|---:|---:|---:|---:|---:|---:|---:|
| **gomutants** | 10 | 1.83 ± 0.02 | 1.00× | 17 | 14 | 3 | 0 | 0 | 0 | 0 | 17 | 108 |
| Gremlins | 10 | 1.46 ± 0.02 | 1.25× faster | 17 | 14 | 3 | 0 | 0 | 0 | 0 | 17 | 86 |
| Mutago | 10 | 1.80 ± 0.03 | 1.02× faster | 17 | 14 | 3 | 0 | 0 | 0 | 0 | 17 | 106 |
| Gooze | 10 | 2.23 ± 0.02 | 1.22× slower | 44 | 41 | 3 | 0 | 0 | 0 | 0 | 44 | 51 |
| Ooze | 10 | 1.65 ± 0.05 | 1.11× faster | 17 | 14 | 3 | 0 | 0 | 0 | 0 | 17 | 97 |
| go-mutesting (Avito) | 1 | 1.80 ± 0.03 | 1.02× faster | 9 | 6 | 3 | 0 | 0 | 0 | 0 | 9 | 200 |
| turango | 10 | 8.44 ± 0.09 | 4.61× slower | 19 | 10 | 9 | 0 | 0 | 0 | 0 | 19 | 444 |

### T2 Medium (`./internal/mutator`) — Universal Arithmetic + Comparison Core

| Tool | W | Wall (s) | vs gomutants | Total | Killed | Lived | Not Cov | Not Viable | Timed Out | Err/Skip | Tested | ms / tested |
|---|---:|---:|---:|---:|---:|---:|---:|---:|---:|---:|---:|---:|
| **gomutants** | 10 | 6.07 ± 0.03 | 1.00× | 79 | 68 | 0 | 0 | 11 | 0 | 0 | 68 | 89 |
| Gremlins | 10 | 5.42 ± 0.03 | 1.12× faster | 79 | 68 | 0 | 0 | 11 | 0 | 0 | 68 | 80 |
| Mutago | 10 | 4.94 ± 0.10 | 1.23× faster | 68 | 68 | 0 | 0 | 0 | 0 | 0 | 68 | 73 |
| Gooze | 10 | 13.32 ± 0.11 | 2.20× slower | 243 | 220 | 22 | 0 | 0 | 0 | 1 | 242 | 55 |
| Ooze | 10 | 9.46 ± 0.24 | 1.56× slower | 79 | 79 | 0 | 0 | 0 | 0 | 0 | 79 | 120 |
| go-mutesting (Avito) | 1 | 9.21 ± 0.05 | 1.52× slower | 29 | 29 | 0 | 0 | 0 | 0 | 0 | 29 | 317 |
| turango | 10 | 59.34 ± 0.43 | 9.78× slower | 105 | 94 | 0 | 0 | 0 | 0 | 11 | 94 | 631 |

### T2b Medium (`google/uuid v1.6.0`) — Universal Arithmetic + Comparison Core

| Tool | W | Wall (s) | vs gomutants | Total | Killed | Lived | Not Cov | Not Viable | Timed Out | Err/Skip | Tested | ms / tested |
|---|---:|---:|---:|---:|---:|---:|---:|---:|---:|---:|---:|---:|
| **gomutants** | 10 | 7.23 ± 0.05 | 1.00× | 110 | 84 | 16 | 10 | 0 | 0 | 0 | 100 | 72 |
| Gremlins | 10 | 20.75 ± 0.07 | 2.87× slower | 110 | 77 | 17 | 14 | 0 | 2 | 0 | 94 | 221 |
| Mutago | 10 | 11.50 ± 0.59 | 1.59× slower | 107 | 84 | 15 | 7 | 0 | 0 | 1 | 99 | 116 |
| Gooze | 10 | 139.97 | 19.35× slower | 365 | 243 | 109 | 0 | 0 | 10 | 3 | 352 | 398 |
| Ooze | 10 | 608.58 | 84.13× slower | 110 | 86 | 24 | 0 | 0 | 0 | 0 | 110 | 5533 |
| go-mutesting (Avito) | 1 | 75.82 ± 0.23 | 10.48× slower | 46 | 38 | 8 | 0 | 0 | 0 | 0 | 46 | 1648 |
| turango | 10 | 51.93 ± 3.86 | 7.18× slower | 179 | 107 | 64 | 0 | 0 | 0 | 8 | 171 | 304 |

### T2b Medium (`google/uuid v1.6.0`) — Exact 14-Operator Ooze Parity

| Tool | W | Wall (s) | vs gomutants | Total | Killed | Lived | Not Cov | Not Viable | Timed Out | Err/Skip | Tested | ms / tested |
|---|---:|---:|---:|---:|---:|---:|---:|---:|---:|---:|---:|---:|
| **gomutants** | 10 | 65.47 | 1.00× | 1340 | 599 | 424 | 35 | 280 | 2 | 0 | 1023 | 64 |
| Ooze | 10 | >900s (capped) | >13.7× slower | — | — | — | — | — | — | — | — | — |

## Track B: Cold Full Run — Default Catalogs (Out-of-the-Box Wait)

Default mutator catalogs intentionally generate different mutant counts. Read wall-clock time alongside `Tested` and `ms / tested`.

### T1 Tiny (`./testdata/simple`) — Default Catalogs (Out-of-the-Box)

| Tool | W | Wall (s) | vs gomutants | Total | Killed | Lived | Not Cov | Not Viable | Timed Out | Err/Skip | Tested | ms / tested |
|---|---:|---:|---:|---:|---:|---:|---:|---:|---:|---:|---:|---:|
| **gomutants** | 10 | 4.24 ± 0.07 | 1.00× | 68 | 55 | 9 | 0 | 4 | 0 | 0 | 64 | 66 |
| Gremlins | 10 | 1.60 ± 0.04 | 2.65× faster | 19 | 16 | 3 | 0 | 0 | 0 | 0 | 19 | 84 |
| Mutago | 10 | 3.40 ± 0.00 | 1.25× faster | 60 | 51 | 9 | 0 | 0 | 0 | 0 | 60 | 57 |
| Gooze | 10 | 2.98 ± 0.06 | 1.42× faster | 61 | 57 | 4 | 0 | 0 | 0 | 0 | 61 | 49 |
| Ooze | 10 | 2.99 ± 0.03 | 1.42× faster | 36 | 28 | 8 | 0 | 0 | 0 | 0 | 36 | 83 |
| go-mutesting (Avito) | 1 | 7.86 ± 0.04 | 1.85× slower | 38 | 30 | 8 | 0 | 0 | 0 | 0 | 38 | 207 |
| gomu | 10 | 3.53 ± 0.03 | 1.20× faster | 98 | 75 | 7 | 0 | 16 | 0 | 0 | 82 | 43 |
| turango | 10 | 18.62 ± 0.19 | 4.39× slower | 51 | 30 | 21 | 0 | 0 | 0 | 0 | 51 | 365 |

### T2 Medium (`./internal/mutator`) — Default Catalogs (Out-of-the-Box)

| Tool | W | Wall (s) | vs gomutants | Total | Killed | Lived | Not Cov | Not Viable | Timed Out | Err/Skip | Tested | ms / tested |
|---|---:|---:|---:|---:|---:|---:|---:|---:|---:|---:|---:|---:|
| **gomutants** | 10 | 37.18 ± 0.47 | 1.00× | 609 | 571 | 0 | 0 | 36 | 2 | 0 | 571 | 65 |
| Gremlins | 10 | 5.88 ± 0.18 | 6.32× faster | 81 | 70 | 0 | 0 | 11 | 0 | 0 | 70 | 84 |
| Mutago | 10 | 6.84 ± 0.14 | 5.43× faster | 104 | 103 | 0 | 0 | 0 | 0 | 1 | 103 | 66 |
| Gooze | 10 | 127.52 | 3.43× slower | 388 | 362 | 22 | 0 | 0 | 1 | 3 | 384 | 332 |
| Ooze | 10 | 608.56 | 16.37× slower | 226 | 226 | 0 | 0 | 0 | 0 | 0 | 226 | 2693 |
| go-mutesting (Avito) | 1 | 145.25 | 3.91× slower | 307 | 307 | 0 | 0 | 0 | 0 | 0 | 307 | 473 |
| gomu | 10 | 116.32 | 3.13× slower | 1017 | 719 | 62 | 0 | 235 | 1 | 0 | 781 | 149 |
| turango | 10 | 466.52 | 12.55× slower | 1548 | 1095 | 375 | 0 | 0 | 0 | 78 | 1470 | 317 |

### T2b Medium (`google/uuid v1.6.0`) — Default Catalogs (Out-of-the-Box)

| Tool | W | Wall (s) | vs gomutants | Total | Killed | Lived | Not Cov | Not Viable | Timed Out | Err/Skip | Tested | ms / tested |
|---|---:|---:|---:|---:|---:|---:|---:|---:|---:|---:|---:|---:|
| **gomutants** | 10 | 122.89 | 1.00× | 1719 | 859 | 488 | 86 | 284 | 2 | 0 | 1347 | 91 |
| Gremlins | 10 | 21.14 | 5.81× faster | 113 | 79 | 17 | 15 | 0 | 2 | 0 | 96 | 220 |
| Mutago | 10 | 26.37 | 4.66× faster | 565 | 433 | 82 | 46 | 0 | 0 | 4 | 515 | 51 |
| Gooze | 10 | 331.53 | 2.70× slower | 1553 | 714 | 781 | 0 | 0 | 16 | 42 | 1495 | 222 |
| Ooze | 10 | >900s (capped) | >7.3× slower | — | — | — | — | — | — | — | — | — |
| go-mutesting (Avito) | 1 | >900s (capped) | >7.3× slower | — | — | — | — | — | — | — | — | — |
| gomu | 10 | 698.35 | 5.68× slower | 2163 | 1025 | 714 | 0 | 387 | 37 | 0 | 1739 | 402 |
| turango | 10 | 294.13 | 2.39× slower | 1679 | 760 | 547 | 0 | 0 | 0 | 372 | 1307 | 225 |

### T4 Multi-Package (`./internal/{gotest,proctree,patch,mutator}`) — Default Catalogs

| Tool | W | Wall (s) | vs gomutants | Total | Killed | Lived | Not Cov | Not Viable | Timed Out | Err/Skip | Tested | ms / tested |
|---|---:|---:|---:|---:|---:|---:|---:|---:|---:|---:|---:|---:|
| **gomutants** | 10 | 95.94 | 1.00× | 983 | 913 | 0 | 0 | 55 | 15 | 0 | 913 | 105 |
| Gremlins | 10 | 22.60 | 4.24× faster | 167 | 140 | 1 | 1 | 24 | 1 | 0 | 141 | 160 |
| Mutago | 10 | 31.93 | 3.00× faster | 368 | 351 | 11 | 0 | 0 | 0 | 6 | 362 | 88 |
| Gooze | 10 | 145.92 | 1.52× slower | 686 | 622 | 56 | 0 | 0 | 2 | 6 | 678 | 215 |
| go-mutesting (Avito) | 1 | 346.00 | 3.61× slower | 522 | 520 | 2 | 0 | 0 | 0 | 0 | 522 | 663 |
| gomu | 10 | 423.23 | 4.41× slower | 1608 | 1175 | 127 | 0 | 292 | 6 | 8 | 1302 | 325 |
| turango | 10 | 514.85 | 5.37× slower | 1874 | 1335 | 430 | 0 | 0 | 0 | 109 | 1765 | 292 |

### T3 Large (`spf13/cobra v1.10.2`) — Default Catalogs (15m Cap)

| Tool | W | Wall (s) | vs gomutants | Total | Killed | Lived | Not Cov | Not Viable | Timed Out | Err/Skip | Tested | ms / tested |
|---|---:|---:|---:|---:|---:|---:|---:|---:|---:|---:|---:|---:|
| **gomutants** | 10 | 422.68 | 1.00× | 2514 | 1878 | 276 | 274 | 77 | 9 | 0 | 2154 | 196 |
| Gremlins | 10 | 429.60 | 1.02× slower | 532 | 328 | 87 | 56 | 60 | 1 | 0 | 415 | 1035 |
| Mutago | 10 | 326.69 | 1.29× faster | 2434 | 1697 | 432 | 303 | 0 | 0 | 2 | 2129 | 153 |
| Gooze | 10 | 297.32 | 1.42× faster | 1370 | 1207 | 162 | 0 | 0 | 1 | 0 | 1369 | 217 |
| Ooze | 10 | error (1) | — | — | — | — | — | — | — | — | — | — |
| go-mutesting (Avito) | 1 | >900s (capped) | >2.1× slower | — | — | — | — | — | — | — | — | — |
| gomu | 10 | error (1) | — | — | — | — | — | — | — | — | — | — |
| turango | 10 | error (1) | — | — | — | — | — | — | — | — | — | — |

## Track C: Cross-Tool Developer-Loop Workflows

Compares incremental modes directly across every tool that supports them (tools lacking a mode are marked `—`; cold full-run wall time is shown for reference).

### `./internal/mutator`

| Tool | Cold Full (s) | PR Diff (s) | Warm Cache Unchanged (s) | Warm Cache 1-File Edit (s) | Single Mutant (s) |
|---|---:|---:|---:|---:|---:|
| **gomutants** | 37.18 ± 0.47 | 2.64 ± 0.28 (4m) | 0.61 ± 0.01 | 43.13 | 1.74 ± 0.00 |
| Gremlins | 5.88 ± 0.18 | 1.93 ± 0.71 (2m) | — | — | 0.73 ± 0.00 |
| Mutago | 6.84 ± 0.14 | 2.85 ± 0.30 (4m) | — | — | skipped |
| Gooze | 127.52 | 1.36 ± 0.03 (6m) | 0.23 ± 0.00 | 130.37 | — |
| Ooze | 608.56 | — | — | — | — |
| go-mutesting (Avito) | 145.25 | — | — | — | — |
| gomu | 116.32 | 118.21 ± 9.60 (782m) | 0.02 ± 0.00 | 10.54 ± 0.05 | — |
| turango | 466.52 | — | 43.39 ± 0.07 | 474.65 | 43.80 ± 0.09 |

### `spf13/cobra v1.10.2`

| Tool | Cold Full (s) | PR Diff (s) | Warm Cache Unchanged (s) | Warm Cache 1-File Edit (s) | Single Mutant (s) |
|---|---:|---:|---:|---:|---:|
| **gomutants** | 422.68 | 4.28 ± 0.03 (5m) | 1.15 ± 0.01 | 438.93 | 2.90 ± 0.01 |
| Gremlins | 429.60 | 2.95 ± 0.01 (1m) | — | — | 1.72 ± 0.01 |
| Mutago | 326.69 | 3.26 ± 0.03 (4m) | — | — | 2.99 ± 0.03 |
| Gooze | 297.32 | 2.28 ± 0.01 (2m) | 0.62 ± 0.00 | 323.54 | — |
| Ooze | error (1) | — | — | — | — |
| go-mutesting (Avito) | >900s (capped) | — | — | — | — |
| gomu | error (1) | skipped | skipped | skipped | — |
| turango | error (1) | — | — | — | — |

## Track D: Concurrency & Scalability (`./internal/mutator`)

Each parallel tool ran its matched-core operator set (`gomu` ran its default catalog) across increasing worker counts. Sequential `go-mutesting` is shown at `W=1` for single-threaded parity.

| Tool | W=1 (s) | W=2 (s) | W=4 (s) | W=10 (s) | Speedup (W=1 → W=10) | Efficiency |
|---|---:|---:|---:|---:|---:|---:|
| **gomutants** | 31.65 ± 0.09 | 14.78 ± 0.07 | 8.95 ± 0.02 | 6.54 ± 0.01 | 4.84× | 48% |
| Gremlins | 25.63 ± 0.48 | 12.46 ± 0.01 | 7.42 ± 0.10 | 5.64 ± 0.03 | 4.55× | 45% |
| Mutago | 17.22 ± 0.01 | 10.26 ± 0.06 | 6.51 ± 0.02 | 5.02 ± 0.03 | 3.43× | 34% |
| Gooze | 76.82 | 40.99 ± 0.07 | 22.70 ± 0.24 | 13.61 ± 0.06 | 5.65× | 56% |
| Ooze | 43.09 ± 0.63 | 22.09 ± 0.46 | 12.78 ± 0.42 | 9.54 ± 0.11 | 4.52× | 45% |
| go-mutesting (Avito) | 9.26 ± 0.05 | — | — | — | 1.00× (seq) | n/a |
| gomu | 411.57 | 215.38 | 135.11 | 114.68 | 3.59× | 36% |
| turango | 95.88 | 74.65 ± 1.19 | 62.29 ± 0.13 | 59.01 ± 0.48 | 1.62× | 16% |

## Track E: Resource Footprint & Timeout Reliability

### E1 — Peak Memory & CPU Utilization (`./internal/mutator`)

Measured in a dedicated `/usr/bin/time` pass (isolated from Hyperfine).

| Tool | W | Wall (s) | User CPU (s) | Sys CPU (s) | Peak RSS (MiB) | Clean Tree |
|---|---:|---:|---:|---:|---:|:---:|
| **gomutants** | 10 | 6.59 | 21.62 | 16.49 | 144.3 | yes |
| Gremlins | 10 | 5.60 | 15.62 | 21.68 | 141.5 | yes |
| Mutago | 10 | 5.05 | 14.62 | 16.29 | 145.3 | yes |
| Gooze | 10 | 14.10 | 50.32 | 49.97 | 1033.0 | yes |
| Ooze | 10 | 9.99 | 42.29 | 32.06 | 127.1 | yes |
| go-mutesting (Avito) | 1 | 9.27 | 11.77 | 12.77 | 244.9 | yes |
| gomu | 10 | 115.93 | 205.04 | 285.56 | 1033.0 | yes |
| turango | 10 | 59.60 | 91.33 | 73.82 | 126.3 | yes |

### E2 — Timeout Sensitivity Under Contention (`./testdata/simple`, Default Timeout vs. Relaxed `coef=15`)

| Tool | Default Timeout: Wall (s) | Default Timeout: Timed Out / Total | Relaxed (`coef=15`): Timed Out / Total |
|---|---:|---:|---:|
| **gomutants** | 4.27 | 0 / 68 | 0 / 68 |
| Gremlins | 1.56 | 0 / 19 | 0 / 19 |
| Mutago | 3.30 | 0 / 60 | 0 / 60 |
| Gooze | 3.11 | 0 / 61 | 0 / 61 |
| Ooze | 3.06 | 0 / 36 | 0 / 36 |
| go-mutesting (Avito) | 7.46 | 0 / 38 | 0 / 38 |
| gomu | 3.73 | 0 / 98 | 0 / 98 |
| turango | 17.03 | 0 / 51 | 0 / 51 |

## Automated Audit Notes

- Matched-mode count divergence in `mutator-matched-core`: `go-mutesting` reported 29 mutants vs `gomutants` 79 (compare `ms / tested mutant` alongside wall clock).
- Matched-mode count divergence in `mutator-matched-core`: `gooze` reported 243 mutants vs `gomutants` 79 (compare `ms / tested mutant` alongside wall clock).
- Matched-mode count divergence in `mutator-matched-core`: `turango` reported 105 mutants vs `gomutants` 79 (compare `ms / tested mutant` alongside wall clock).
- Matched-mode count divergence in `small-matched-core`: `go-mutesting` reported 9 mutants vs `gomutants` 17 (compare `ms / tested mutant` alongside wall clock).
- Matched-mode count divergence in `small-matched-core`: `gooze` reported 44 mutants vs `gomutants` 17 (compare `ms / tested mutant` alongside wall clock).
- Matched-mode count divergence in `uuid-matched-core`: `go-mutesting` reported 46 mutants vs `gomutants` 110 (compare `ms / tested mutant` alongside wall clock).
- Matched-mode count divergence in `uuid-matched-core`: `gooze` reported 365 mutants vs `gomutants` 110 (compare `ms / tested mutant` alongside wall clock).
- Matched-mode count divergence in `uuid-matched-core`: `turango` reported 179 mutants vs `gomutants` 110 (compare `ms / tested mutant` alongside wall clock).

## Methodology & Caveats

- **Isolated fixtures:** Every tool executes inside its own fresh temporary git-initialized copy of the target so in-place mutators (`go-mutesting`) and injected test files (`ooze`) never touch the repository or bias other tools.
- **Strongest native modes:** Every tool is given its fastest documented execution flags (`Gremlins --test-selection --map-workers`, `Mutago --coverage --per-test`, `Gooze --go-cache shared`, `Ooze ooze.Parallel()`, `turango -mutatescope=impact`).
- **Sequential vs. parallel:** `avito-tech/go-mutesting` has no native `--workers` flag and always runs at `W=1`; compare its single-threaded efficiency directly against Track D `W=1`.
- **Matched-core granularity:** `gomutants`, `Gremlins`, `Mutago`, and `Ooze` map 1:1 on arithmetic + comparison operators; `Gooze --mutagens arithmetic,comparison` emits all 5 comparison replacements per site; `turango` bundles logical `&&`/`||` inside `operator/binary`; `go-mutesting`'s `expression/comparison` covers boundary swaps only; `gomu v0.3.0` has no CLI mutator filter flag and runs its default 18-mutator set only.
- **Normalized throughput:** `ms / tested` divides wall-clock milliseconds by `KILLED + LIVED` only, excluding uncovered, non-viable, timed-out, errored, and skipped mutants.
- **Mutago default file filtering:** `Mutago v2.10.46` defaults to `skip_without_test: true`, which skips production files lacking an exact `<name>_test.go` companion (visible in Track B on `mutator-defaults` and `uuid-defaults`). Matched, scaling, and dev-loop tracks pass `skip_without_test: false` so every tool mutates the same source files.
- **Large-target cap & cobra failures:** Invocations exceeding `MAX_RUN_SEC` (default 900s / 15 min) are terminated cleanly and recorded as `>900s (capped)`. On `spf13/cobra`, `Ooze v0.2.0` failed offline `go.sum` verification (`stretchr/objx` under `cobra`'s `go 1.15` module rules), `gomu v0.3.0` walked all 19 files (~4,500+ mutants) and caused host OOM reboots in Track C (guarded as `skipped` by default), and `turango` exited 1 at report write.
