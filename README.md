[![OpenSSF Scorecard](https://api.scorecard.dev/projects/github.com/gomutants/gomutants/badge)](https://scorecard.dev/viewer/?uri=github.com/gomutants/gomutants)
[![codecov](https://codecov.io/gh/gomutants/gomutants/graph/badge.svg?token=XNXMEJDGV2)](https://codecov.io/gh/gomutants/gomutants)
[![Mutation testing badge](https://img.shields.io/endpoint?style=flat&url=https%3A%2F%2Fbadge-api.stryker-mutator.io%2Fgithub.com%2Fgomutants%2Fgomutants%2Fmain)](https://dashboard.stryker-mutator.io/reports/github.com/gomutants/gomutants/main)
[![Quality Gate Status](https://sonarcloud.io/api/project_badges/measure?project=gomutants_gomutants&metric=alert_status)](https://sonarcloud.io/summary/new_code?id=gomutants_gomutants)
[![Security & Static Analysis](https://github.com/gomutants/gomutants/actions/workflows/security.yml/badge.svg?branch=main)](https://github.com/gomutants/gomutants/actions/workflows/security.yml)
[![Go Reference](https://pkg.go.dev/badge/github.com/gomutants/gomutants.svg)](https://pkg.go.dev/github.com/gomutants/gomutants)
[![License: MIT](https://img.shields.io/badge/License-MIT-yellow.svg)](https://opensource.org/licenses/MIT)

# gomutants

**Fast, incremental mutation testing for Go — PR diffs in seconds, memory-capped, and safe against infinite loops.**

Coverage tells you a line ran; **gomutants** proves your tests would catch it breaking. One dependency, zero working-tree edits, per-test routing, adaptive timeouts, and a checkpointed cache — built to run in CI and your local loop without stalling or OOMing your machine ([benchmarks](#benchmark-snapshot)).

## The Go Development Loop

```bash
# 1. Find test gaps introduced on this branch.
gomutants --changed-since main -o mutants.json ./...

# 2. Add or strengthen a test for a surviving mutant.

# 3. Verify that exact mutant instead of rerunning the whole package.
gomutants --run-mutant-id \
  'internal/cli/cli.go:parseArgs:CONDITIONALS_BOUNDARY#2' \
  --threshold-efficacy 100 ./...

# 4. Rerun the changed scope — unaffected verdicts come from the cache.
gomutants --changed-since main ./...
```

The targeted rerun bypasses the cached verdict, runs only the covering tests, and writes the fresh result back to the cache. Exit `0` = killed, `10` = still `LIVED`, `1` = no verdict (`NOT COVERED`, `NOT VIABLE`, `TIMED OUT`, `EQUIVALENT`, or `INFRA ERROR`). Mutations are applied via `go test -overlay`, so your source tree is never modified.

## Highlights

- **Adopt incrementally:** `--changed-since <ref>` scopes runs to your branch diff (including uncommitted tracked edits; `git add` new files first), `--baseline` / `--baseline-update` ratchets legacy repos by failing CI and PR annotations only on new survivors, and `--shard INDEX/TOTAL` + `gomutants merge` splits full-tree runs across parallel CI matrix jobs.
- **Run only relevant tests:** Per-test coverage routing targets covering tests per mutant; `--integration` extends routing across importing packages.
- **Verify one fix directly:** Stable mutant IDs (`file:func:TYPE#n`) and unique prefixes let you retest a single survivor with `--run-mutant-id`.
- **Keep completed work:** Package-scoped content-addressed cache tracks sources, local deps, `//go:embed` inputs, and tests, with mid-run checkpoints so interrupted runs resume cleanly.
- **34 mutators + sensible defaults:** 17 token-level, 7 block-level, 4 return-value, and 6 Go-idiomatic mutators (`gomutants --list-mutators`), stdlib logging excluded automatically via `--exclude-calls`, adaptive per-mutant timeouts, and process-group memory caps.
- **Conservative outcomes:** Compile errors (`NOT VIABLE`), host/OOM faults (`INFRA ERROR`), and opt-in compiler-proven equivalent mutants (`--detect-equivalent`) never inflate efficacy or poison the cache.
- **Actionable reports:** Terminal diffs, gremlins-compatible JSON, Stryker v2 JSON, self-contained HTML (`--html-output`), GitHub PR annotations, and a [Claude Code plugin](plugin/README.md).

> **When it isn't the right fit:** For a one-off scan, a tiny package, or a thin test suite (<70% line coverage), up-front coverage collection and per-test mapping can outweigh caching and routing savings.

## Installation

Requires **Go 1.26+** (both to build gomutants and to run `go test` on the target project). Linux and macOS (amd64/arm64) are tested in CI; Windows works wherever `go` does.

### Go Install

```bash
go install github.com/gomutants/gomutants@1f168cd748ccd813f1b5c6a508f54c5a8724cdbe # v0.7.4
```

### GitHub Action

```yaml
- uses: actions/checkout@de0fac2e4500dabe0009e67214ff5f5447ce83dd # v6.0.2
  with:
    fetch-depth: 0  # required so --changed-since can reach the merge base
- uses: gomutants/gomutants@1f168cd748ccd813f1b5c6a508f54c5a8724cdbe # v0.7.4
  with:
    args: --changed-since origin/${{ github.base_ref }} ./...
```

Each `LIVED` mutant on a changed line appears as an inline PR warning (`--annotations=github` is added automatically). Fails on any `LIVED` mutant by default (`threshold-efficacy: 100`; set `""` for advisory annotations).

| Input | Default | Description |
|---|---|---|
| `args` | _required_ | Arguments forwarded to `gomutants`. |
| `version` | `latest` | Release tag/SHA (`latest` resolves to newest stable; RCs require an explicit tag). |
| `threshold-efficacy` | `100` | Minimum `KILLED/(KILLED+LIVED)` `%` (below → exit `10`; `""` disables). |
| `threshold-mcover` | _empty_ | Minimum `(KILLED+LIVED)/(KILLED+LIVED+NOT_COVERED)` `%` (below → exit `11`). |
| `working-directory` | `.` | Directory containing `go.mod`. |
| `cache` | `.gomutants-cache.json` | Incremental cache path (`off` disables). Pair with `actions/cache` across CI runs. |
| `baseline` | _empty_ | Committed baseline file of known survivors (ratchet mode; exit `10` on new survivors; set `threshold-efficacy: ""` to gate strictly on the baseline). |
| `shard` | _empty_ | Optional `INDEX/TOTAL` shard specifier (e.g. `1/4`) for parallel CI matrix jobs; disables the default `auto` per-shard efficacy gate so a follow-up `gomutants merge` job enforces thresholds. |
| `output` | _empty_ | Optional JSON report path forwarded as `--output` (e.g. `shard-${{ matrix.shard }}.json`). |

See [`action.yml`](action.yml) for the full definition.

### Direct Binary & Source

Binaries for Linux and macOS (amd64/arm64) are attached to every [release](https://github.com/gomutants/gomutants/releases):

```bash
VERSION=0.7.4
OS=$(uname -s | tr '[:upper:]' '[:lower:]')
ARCH=$(uname -m | sed 's/x86_64/amd64/;s/aarch64/arm64/')
curl -fL "https://github.com/gomutants/gomutants/releases/download/v${VERSION}/gomutants_${VERSION}_${OS}_${ARCH}.tar.gz" \
  | tar -xz
sudo mv gomutants /usr/local/bin/
```

Or build from source: `git clone https://github.com/gomutants/gomutants.git && cd gomutants && go build ./...`

### Verifying Releases

Every release (including `-rcN` pre-releases) is append-only and ships SHA256 `checksums.txt`, keyless Sigstore cosign signatures (`checksums.txt.sigstore.json`), SPDX SBOMs (`*.spdx.json`), and SLSA Level 3 provenance.

<details>
<summary>Verification commands</summary>

```bash
# Verify cosign signature & checksums (releases up to v0.6.1 used szhekpisov/gomutants)
cosign verify-blob checksums.txt \
  --bundle checksums.txt.sigstore.json \
  --certificate-identity-regexp '^https://github.com/(szhekpisov|gomutants)/gomutants/' \
  --certificate-oidc-issuer 'https://token.actions.githubusercontent.com'
shasum -a 256 --check checksums.txt --ignore-missing   # Linux: sha256sum

# Verify SLSA provenance
gh attestation verify gomutants_<VERSION>_linux_amd64.tar.gz \
  --repo gomutants/gomutants
```

</details>

## Quick Usage

```bash
gomutants ./...                                         # whole module
gomutants --changed-since origin/main ./...             # PR-changed lines only
gomutants --baseline .gomutants-baseline.json ./...     # ratchet mode (fail only on new survivors)
gomutants unleash ./...                                 # gremlins-compatible alias
gomutants --threshold-efficacy 80 -q ./...              # CI gate (exit 10 below threshold)
gomutants --html-output mutation-report.html ./...      # self-contained HTML report
gomutants --stryker-output stryker-report.json ./...    # Stryker Dashboard / elements v2 JSON
gomutants --dry-run ./...                               # list mutants without running tests
gomutants --list-mutators                               # inspect all 34 registered mutators
gomutants --exclude-files 'vendor/,_gen\.go$' ./...     # skip generated / vendored files
gomutants --exclude-calls '*.Debug,*.Infof' ./...       # extend stdlib-logging exclusions
gomutants --changed-since main --test-flags '-short' ./... # faster pre-push on property suites
```

- **Config file:** Auto-loads `.gomutants.yml` from the project root (priority: defaults < config < CLI flags). See [`.gomutants.yml.example`](.gomutants.yml.example) for all options.
- **Claude Code plugin:** Run `/gomutants:mutants` to analyze changed code and draft concrete `*_test.go` cases for survivors. Install via `/plugin marketplace add gomutants/gomutants` then `/plugin install gomutants@gomutants` — see [`plugin/README.md`](plugin/README.md).
- **Exit codes:** `0` pass, `1` runtime/build/interrupted error, `2` usage/config error, `10` below `--threshold-efficacy` or new survivors vs. `--baseline`, `11` below `--threshold-mcover`.

## How It Compares

gomutants focuses on the end-to-end development loop with predictable memory and timeouts. Competitors can be a better fit when their distinct strength is the priority — [Mutago](https://github.com/quality-gates/mutago) for fastest cold full runs on timeout-free suites or agentic JSON, [Gremlins](https://github.com/go-gremlins/gremlins) for a lightweight 5-operator run with `--cross-package`, [Gooze](https://github.com/gooze-dev/gooze) for native CI sharding/OCI report transport, SARIF, or an interactive TUI, [Ooze](https://github.com/gtramontina/ooze) for custom Go-test-embedded viruses, [go-mutesting (Avito)](https://github.com/avito-tech/go-mutesting) for a minimal sequential AST mutator with custom `--exec`, [gomu](https://github.com/sivchari/gomu) for automated GitHub PR comments and simple file-level history, or [turango](https://github.com/jh125486/turango) for a `go test` drop-in shim with type-checked `constswap`.

| Tool | Mutators | Isolation | Parallelism | Test Selection | Diff Scope¹ | Single Mutant | Persistent Cache | Timeout Policy | Memory Cap | Extras |
|---|---:|---|---|---|---|---|---|---|---|---|
| **gomutants** | 34 | `-overlay` | workers (`NumCPU`) | per-test (default) + `--integration` | lines (`--changed-since`) | yes (+ cache) | pkg-sound (+ deps/embed, cov, checkpoints) | adaptive per-test | 2 GiB proc-group (default, Unix) | `--baseline`, TCE, Stryker/HTML, GitHub annot., Claude plugin |
| [Mutago 2.10.46](https://github.com/quality-gates/mutago) | 33 | `-overlay` | workers (`NumCPU`) | opt-in (`--per-test`) | lines (`--git-diff-lines`) | `--run-mutant-id` | no | fixed 10s / opt-in suite coef | no | `--baseline`, agentic JSON, GitLab/HTML |
| [Gremlins 0.8.0](https://github.com/go-gremlins/gremlins) | 5 (10) | `-overlay` | workers (`NumCPU`) | opt-in (`--test-selection`) | lines (`--diff`) | `--mutant` | no (cov/map only) | pkg coef + min/max | opt-in (Unix) | `--cross-package`, `//nomutant` |
| [Gooze 1.8.0](https://github.com/gooze-dev/gooze) | 9 (12) | `-overlay` / `deep-copy` | opt-in (`-p`, def `1`) | full pkg (opt-in cov skip) | lines (`--diff`) | no | pkg-aware (+ interrupt resume) | fixed 120s (`--mutation-timeout`) | opt-in (Linux + disk) | sharding (`-s`), OCI, SARIF, `--arid`, TUI |
| [Ooze 0.2.0](https://github.com/gtramontina/ooze) | 14 | temp copy | `go test -parallel` | full suite | no | no | no | `go test` (10m) | no | Go-test library, custom viruses |
| [go-mutesting](https://github.com/avito-tech/go-mutesting) | 15 | in-place rewrite | sequential (`W=1`) | full pkg suite | no | no | no | fixed 10s (`--exec-timeout`) | no | custom `--exec`, HTML, MD5 blacklist |
| [gomu 0.3.0](https://github.com/sivchari/gomu) | 18 | `-overlay` | workers (def `4`) | full pkg suite | files (`--base-sha`) | no | file + test hash | fixed 30s (`--timeout`) | no | GitHub PR comments, HTML |
| [turango](https://github.com/jh125486/turango) | 14 | dep copy / `worktree` | file-level (`-mutateparallel`) | opt-in (`-mutatescope=impact`) | no | `-mutatemutant` | resumable JSONL (`-mutatecache`) | baseline-derived (`-mutatetimeout`) | no | `go test` shim, TCE, `constswap`, `-mutateestimate` |

¹ All four line-diff tools (`gomutants`, `Mutago`, `Gremlins`, `Gooze`) include uncommitted working-tree edits. Mutator counts show `default (total)` when extra operators are opt-in.

_Reviewed 2026-12-09 against linked releases (`go-mutesting` @ `9ce5f73`, `turango` @ `0c91846`, matching [`benchmarks/install-tools.sh`](benchmarks/install-tools.sh)). Mutator-set equivalence reports: strict superset of ooze v0.2.0 ([uuid](docs/equivalence/ooze/uuid.md)) and equivalent on viable shared mutators to gremlins v0.6.0 ([uuid](docs/equivalence/gremlins/uuid.md), [cobra](docs/equivalence/gremlins/cobra.md))._

### Benchmark Snapshot

Measured on Apple M1 Pro (`go1.27.3`, 10 workers, 3-run Hyperfine means for fast/medium/incremental modes, [`benchmarks/results.md`](benchmarks/results.md)):

**Cold engine comparison & resource footprint** (arithmetic + comparison core, 10 workers, cache off):

| Tool | `testdata/simple` | `./internal/mutator` | `google/uuid v1.6.0` | `uuid` ms / tested | Peak RSS (`mutator`) |
|---|---:|---:|---:|---:|---:|
| **gomutants** | 1.83 s | 6.07 s | **7.23 s** (100m) | **72** | 144 MiB |
| Mutago 2.10.46 | 1.80 s | **4.94 s** | 11.50 s (99m) | 116 | 145 MiB |
| Gremlins 0.8.0 | **1.46 s** | 5.42 s | 20.75 s (94m) | 221 | 142 MiB |
| Gooze 1.8.0¹ | 2.23 s | 13.32 s | 139.97 s (352m) | 398 | 1,033 MiB |
| Ooze 0.2.0² | 1.65 s | 9.46 s | 608.58 s (110m) | 5,533 | 127 MiB |
| go-mutesting (Avito, W=1) | 1.80 s | 9.21 s | 75.82 s (46m) | 1,648 | 245 MiB |
| turango | 8.44 s | 59.34 s | 51.93 s (171m) | 304 | **126 MiB** |
| gomu 0.3.0³ | 3.53 s | 116.32 s | 698.35 s (1,739m) | 402 | 1,033 MiB |

¹ Gooze tests ~3.3× more comparison mutants per site (`55 ms/tested` on timeout-free `mutator`, `398 ms/tested` with 10 fixed-timeout stalls on `uuid`).
² Ooze has no per-mutant timeout (inherits `go test`'s 10m default); on Ooze's exact 14-operator set (`uuid-ooze14`), `gomutants` finished in **65.5 s** (1,023 tested) vs. Ooze **>900 s (capped)**.
³ `gomu v0.3.0` has no CLI mutator filter flag; numbers shown are its default 18-mutator catalog (`82` / `781` / `1,739` tested).

**Cross-tool developer loop (`spf13/cobra v1.10.2`, 10 workers):**

| Tool | Cold full run | PR diff (1-line commit) | Warm cached rerun | Single mutant |
|---|---:|---:|---:|---:|
| **gomutants** (28 mutators) | 422.7 s (2,154m) | 4.28 s (5m, **99×**) | 1.15 s (**368×**) | 2.90 s (**146×**) |
| Gremlins 0.8.0 (5 mutators) | 429.6 s (415m) | 2.95 s (1m) | — | **1.72 s** |
| Mutago 2.10.46 (33 mutators) | 326.7 s (2,129m) | 3.26 s (4m) | — | 2.99 s |
| Gooze 1.8.0 (9 mutators) | **297.3 s** (1,369m) | **2.28 s** (2m) | **0.62 s** | — |
| go-mutesting (Avito, W=1) | >900 s (capped) | — | — | — |
| Ooze 0.2.0 / gomu 0.3.0 / turango | err⁴ | — / skipped⁴ / — | — / skipped⁴ / — | — |

⁴ On `cobra`, `Ooze` hit a transitive `go.sum` mismatch (`stretchr/objx`), `gomu` triggered macOS OOM reboots on `command.go` (on `./internal/mutator` it ran warm cache in `0.02 s` and PR diff in `118.2 s`), and `turango` exited 1 at report write (on `./internal/mutator` its warm cache took `43.4 s` and single-mutant `43.8 s`).

In CI, gomutants gates its own multi-package PRs at 100% efficacy and coverage with `--changed-since` in **2m 45s** ([example PR run](https://github.com/gomutants/gomutants/actions/runs/48111920801)), compared to **68+ min** for the full-tree post-merge run ([`.github/workflows/mutation.yml`](.github/workflows/mutation.yml)).

See [`benchmarks/results.md`](benchmarks/results.md), [`benchmarks/devloop-results.md`](benchmarks/devloop-results.md), and [`docs/performance.md`](docs/performance.md) for all 8 tools, concurrency scaling, Peak RSS, and reproduction scripts.

## Documentation

- [**Usage & Reference**](docs/usage.md) — all flags, 34 mutators, baseline ratchet mode, inline `// gomutants:disable*` directives, call-site exclusion, `--integration`, `--test-flags`, JSON schema & stable IDs, and report formats.
- [**How It Works**](docs/how-it-works.md) — pipeline phases, per-test routing & survivor re-checks, memory caps & `INFRA ERROR` classification, adaptive timeouts, cache invalidation, and TCE.
- [**Configuration Reference**](.gomutants.yml.example) — every `.gomutants.yml` key with defaults and notes.
- [**Performance & Benchmarks**](docs/performance.md) & [**Current Harness Results**](benchmarks/results.md) — cross-tool timings and methodology.
- [**Self-Mutation Coverage**](docs/MUTATION_COVERAGE.md) — gomutants gates itself at **100% test efficacy** and **100% mutant coverage** with **zero inline suppressions** across all 12 packages on every PR and push to `main`.
- [**Mutator Equivalence Reports**](docs/equivalence/README.md) — position-level comparisons against gremlins and ooze.
- [**Claude Code Plugin**](plugin/README.md) — `/gomutants:mutants` slash command setup and usage.

## Security & Contributing

- **Checks:** Every push and PR runs unit/integration/fuzz tests, [govulncheck](https://pkg.go.dev/golang.org/x/vuln/cmd/govulncheck), [zizmor](https://github.com/zizmorcore/zizmor), [golangci-lint](https://golangci-lint.run/), OpenSSF Scorecard, and 100% self-mutation testing.
- **Security policy:** Report vulnerabilities privately via [GitHub Security Advisories](https://github.com/gomutants/gomutants/security/advisories/new) — see [`SECURITY.md`](SECURITY.md).
- **Issues & PRs:** [Open an issue](https://github.com/gomutants/gomutants/issues/new) for bugs or feature requests. Maintainers: see [`RELEASING.md`](RELEASING.md).

<details>
<summary>Development setup</summary>

```bash
git clone https://github.com/gomutants/gomutants.git
cd gomutants
go build ./...
go test ./...                    # unit + integration tests (Go 1.26+)
go test -race ./...              # race detector
./gomutants ./internal/<pkg>/    # mutation-test one package locally
```

</details>

## License

[MIT](LICENSE).
