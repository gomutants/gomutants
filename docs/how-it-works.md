# How gomutants Works

## Pipeline Overview

1. **Resolve packages** via `go list -json` (and, when caching is enabled, resolve transitive local dependencies and `//go:embed` inputs via `go list -deps -test -json`).
2. **Collect coverage** with `go test -coverprofile`, or replay the memoized profile from the cache when all inputs match. Mutants on uncovered lines are marked `NOT COVERED` upfront.
3. **Measure baseline test time** to compute the global timeout ceiling (`baseline × --timeout-coefficient`). When `--adaptive-timeout=false`, this is also the per-mutant deadline.
4. **Discover mutants** by walking the Go AST and emitting byte-level patches. Unary `&` (address-of) is skipped; unary `-` is emitted by a single mutator (`INVERT_NEGATIVES`).
5. **Consult the incremental cache** (unless `--cache=off` or bypassed by `--run-mutant-id`). Cache hits reuse stored verdicts immediately. When every pending mutant hits the cache, the per-test coverage map and worker pool are skipped altogether.
6. **Build the per-test coverage map** (only when uncached mutants remain). Test binaries are compiled once; each test runs solo with `-test.run=<one>` (with `$GOROOT/bin` prepended to `PATH`, matching `go test`) to record both line coverage and wall-time duration.
7. **Execute mutants in parallel** across `--workers` workers using stable per-worker temp files and `go test -overlay` so the working tree is never modified.
8. **Detect equivalent mutants** (opt-in via `--detect-equivalent`) using Trivial Compiler Equivalence (TCE).

---

## Per-Test Routing & Survivor Re-Check

For each uncached mutant:

- gomutants looks up the tests covering its line, builds each covering package's test binary with the mutant applied (`go test -c -overlay -vet=off`), and runs it from the package directory with `-test.run=<regex>`.
- The per-mutant deadline starts **after** compilation finishes, so slow builds under worker contention do not produce false `TIMED OUT` results.
- **Survivor re-check:** A mutant that survives routed tests is re-checked against its package's full test suite (or, under `--integration` / `--coverpkg`, every package whose test binary links it) before being reported `LIVED`. This catches order-dependent tests that fail/skip when run alone, while keeping fast routed execution for killed mutants. The summary's `Re-checked` line reports how many survivors were re-checked and killed.
- **Test-group verification:** Tests that fail or time out solo are excluded from routing so they cannot produce false kills. Every multi-test group covering a mutated line is also run once cleanly during map construction to catch inter-test state interference; failing groups fall back to the package's full suite with a warning.
- **Ephemeral-port retry:** If a group check fails due to port exhaustion (`EADDRNOTAVAIL` / `EAGAIN` from `TIME_WAIT` sockets), it retries after `5s`, `10s`, `20s`, and `40s` at half concurrency before falling back.

---

## Memory Cap & OOM Handling

Each mutant's build and test binary runs in its own process group with a capped output buffer (1 MiB per stream) and a process-group memory cap (`--memory-cap`, default `2GiB`, `off` disables polling; Windows has no RSS cap and relies on timeouts only).

### Measurement

- **Linux:** Groups watched processes by process-group ID from `/proc/<pid>/stat` and sums proportional set size (`Pss:`) from `/proc/<pid>/smaps_rollup` (counting shared pages proportionally for multi-process children such as headless browsers), falling back to RSS from `/proc/<pid>/stat` if `smaps_rollup` is unreadable.
- **Other Unixes:** Sums RSS via `/bin/ps` (shared pages counted per process).
- Polled once per second.

### Classification & Auto-Raising

- **Build exceeds cap:** Killed and classified directly as `INFRA ERROR` (`building <pkg> went over the X MiB memory cap ...`). Builds have no per-mutant deadline, only a 10-minute hang stop (which also reports `INFRA ERROR`).
- **Test run exceeds cap:**
  - If a test already reported `--- FAIL:` or `panic:` before the kill, it counts as `KILLED`.
  - Otherwise, the first time a package's test run hits the cap, gomutants measures that package's clean full suite (capped at 4× `--memory-cap`):
    - If clean usage exceeds half the cap, that package's test runs automatically get `2 × clean usage` (up to `4 × --memory-cap`) and the mutant is retried.
    - If clean usage exceeds `4 × --memory-cap` or cannot be measured, cap-exceeded runs for that package report `INFRA ERROR` (not cached) instead of `TIMED OUT`.
    - Otherwise, the mutant is classified as `TIMED OUT` (`testing <pkg> went over the X MiB memory cap ...`).
- **Container sizing:** Because `--workers` runs execute concurrently and polling is 1 Hz, size container memory limits for `--workers × cap` (or `--workers × 4 × cap` for auto-raised suites), plus headroom for uncapped setup phases (coverage, per-test map, baseline, `--detect-equivalent`).
- **Cache interaction:** `--memory-cap` is not part of the cache key; after raising it, re-check a cached `TIMED OUT` with `--run-mutant-id` or clear the cache.

### `INFRA ERROR` Classification

Recognized environmental failures are separated from real test kills so infrastructure faults never inflate efficacy or poison the cache:

- **Syscall errnos:** gomutants' own file/exec errors are matched on errno (`ENOSPC`, `ENOMEM`, `EMFILE`, etc.).
- **Explicit test failure wins:** Any `--- FAIL:` or `panic:` in test output is always `KILLED`, even if a mutation indirectly exhausts host resources (e.g. dropping `defer f.Close()`).
- **Phase-scoped matching:** Build stderr is toolchain-authored, so compile errors map to `NOT VIABLE` and toolchain resource errors (`resource temporarily unavailable`, `ld: out of memory`) map to `INFRA ERROR`. Once a test binary runs, stdout/stderr are merged, so only unambiguous runtime errors (`fatal error: out of memory`) match.
- **External `signal: killed`:** A `SIGKILL` not sent by gomutants' deadline or memory monitor (typically a cgroup OOM-kill below `--memory-cap`) is reported as `INFRA ERROR`.

---

## Performance Optimizations

- **Adaptive per-mutant timeouts:** `clamp(sum(selected test durations) × --timeout-margin, --timeout-min, global ceiling)`, applied strictly after binary compilation. Fast unit tests trip infinite loops in ~2s instead of waiting minutes. Uncovered fallback runs and survivor re-checks use the global ceiling (and reuse the already-compiled test binary). Disable with `--adaptive-timeout=false`.
- **Worker CPU budgeting:** Sets `GOMAXPROCS = NumCPU / workers` per child process to avoid `workers × NumCPU` oversubscription.
- **Package/file dispatch order:** Pending mutants are sorted by `(Pkg, File, Offset)` so subsequent mutants in the same package reuse Go's warm build cache (measured ~17% wall-clock reduction).
- **`-vet=off` during mutant builds:** Skips redundant `go vet` runs on every mutant compile (measured 17–39% per-mutant speedup).

---

## Incremental Cache

The default content-addressed cache (`.gomutants-cache.json`) is checked before building the per-test coverage map and checkpointed every `--checkpoint-interval` (default `10s`) so interrupted runs resume cleanly.

A cached verdict is reused only when every input that could change the outcome is byte-identical:

- The mutated file and all other non-test files in its package.
- Transitive local production dependencies (main module + local filesystem `replace` targets) and their `//go:embed` inputs.
- All `*_test.go` files in the package, their transitive local test dependencies, and their `//go:embed` inputs.
- Under `--integration` or explicit `--coverpkg`, the sources, embeds, and transitive local test dependencies of every other in-scope package whose tests depend on the mutant's package.
- The Go toolchain version, `go.mod`/`go.sum`, and `--test-flags` (preserving flag order).

Invalidation is deliberately package-scoped because mutants compile as part of their package and tests share package helpers/fixtures. The memoized coverage profile uses the same dependency/embed fingerprinting. `INFRA ERROR` outcomes are never cached.

---

## Equivalent-Mutant Detection (`--detect-equivalent`)

When enabled, gomutants recompiles each surviving mutant with package-scoped `-gcflags=-S` under the same overlay and compares normalized assembly against a once-per-package reference compile of the original source.

- Identical assembly means the compiler folded the mutation away — no test can observe it — so the mutant is reclassified `EQUIVALENT` and removed from the `test_efficacy` denominator.
- Sound (one-sided): any real codegen difference diverges the hash, so a killable mutant is never marked equivalent.
- Adds one package compile per survivor, so it is opt-in.
