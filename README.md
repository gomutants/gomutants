[![OpenSSF Scorecard](https://api.scorecard.dev/projects/github.com/gomutants/gomutants/badge)](https://scorecard.dev/viewer/?uri=github.com/gomutants/gomutants)
[![codecov](https://codecov.io/gh/gomutants/gomutants/graph/badge.svg?token=XNXMEJDGV2)](https://codecov.io/gh/gomutants/gomutants)
[![Mutation testing badge](https://img.shields.io/endpoint?style=flat&url=https%3A%2F%2Fbadge-api.stryker-mutator.io%2Fgithub.com%2Fgomutants%2Fgomutants%2Fmain)](https://dashboard.stryker-mutator.io/reports/github.com/gomutants/gomutants/main)
[![Quality Gate Status](https://sonarcloud.io/api/project_badges/measure?project=gomutants_gomutants&metric=alert_status)](https://sonarcloud.io/summary/new_code?id=gomutants_gomutants)
[![Security & Static Analysis](https://github.com/gomutants/gomutants/actions/workflows/security.yml/badge.svg?branch=main)](https://github.com/gomutants/gomutants/actions/workflows/security.yml)
[![Go Reference](https://pkg.go.dev/badge/github.com/gomutants/gomutants.svg)](https://pkg.go.dev/github.com/gomutants/gomutants)
[![License: MIT](https://img.shields.io/badge/License-MIT-yellow.svg)](https://opensource.org/licenses/MIT)

# gomutants

**Fast, incremental mutation testing built for real Go codebases.**

Coverage tells you a line ran. **gomutants** tells you whether a test would catch it breaking — **1.6×–84× faster cold** than 7 Go competitors on `google/uuid`, and turning a **7-minute** full scan of `spf13/cobra` into **4.3 s** for a PR diff, **2.9 s** to verify a single mutant, and **1.2 s** on a cached rerun ([see benchmarks](#benchmark-snapshot)). Mutations run via `go test -overlay` with per-test routing, adaptive timeouts, and a checkpointed cache, so your working tree is never touched.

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

- **Scope to your change:** `--changed-since <ref>` diffs from the merge base (including uncommitted tracked edits; `git add` new files first).
- **Run only relevant tests:** Per-test coverage routing targets covering tests per mutant; `--integration` extends routing across importing packages.
- **Verify one fix directly:** Stable mutant IDs (`file:func:TYPE#n`) and unique prefixes let you retest a single survivor with `--run-mutant-id`.
- **Keep completed work:** Package-scoped content-addressed cache tracks sources, local deps, `//go:embed` inputs, and tests, with mid-run checkpoints so interrupted runs resume cleanly.
- **28 mutators + sensible defaults:** 17 token-level, 7 block-level, and 4 return-value mutators (`gomutants --list-mutators`), stdlib logging excluded automatically via `--exclude-calls`, adaptive per-mutant timeouts, and process-group memory caps.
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
gomutants unleash ./...                                 # gremlins-compatible alias
gomutants --threshold-efficacy 80 -q ./...              # CI gate (exit 10 below threshold)
gomutants --html-output mutation-report.html ./...      # self-contained HTML report
gomutants --stryker-output stryker-report.json ./...    # Stryker Dashboard / elements v2 JSON
gomutants --dry-run ./...                               # list mutants without running tests
gomutants --list-mutators                               # inspect all 28 registered mutators
gomutants --exclude-files 'vendor/,_gen\.go$' ./...     # skip generated / vendored files
gomutants --exclude-calls '*.Debug,*.Infof' ./...       # extend stdlib-logging exclusions
gomutants --changed-since main --test-flags '-short' ./... # faster pre-push on property suites
```

- **Config file:** Auto-loads `.gomutants.yml` from the project root (priority: defaults < config < CLI flags). See [`.gomutants.yml.example`](.gomutants.yml.example) for all options.
- **Claude Code plugin:** Run `/gomutants:mutants` to analyze changed code and draft concrete `*_test.go` cases for survivors. Install via `/plugin marketplace add gomutants/gomutants` then `/plugin install gomutants@gomutants` — see [`plugin/README.md`](plugin/README.md).
- **Exit codes:** `0` pass, `1` runtime/build/interrupted error, `2` usage/config error, `10` below `--threshold-efficacy`, `11` below `--threshold-mcover`.

## How It Compares

gomutants focuses on the end-to-end development loop with predictable memory and timeouts. Competitors can be a better fit when their distinct strength is the priority — [Mutago](https://github.com/quality-gates/mutago) for fastest cold full runs on timeout-free suites or agentic JSON, [Gremlins](https://github.com/go-gremlins/gremlins) for a fast lightweight 5-operator run, [Gooze](https://github.com/gooze-dev/gooze) for native CI sharding/OCI transport, or [Ooze](https://github.com/gtramontina/ooze) for custom Go-test-embedded viruses.

| Capability | gomutants | Mutago 2.10.46 | Gremlins 0.8.0 | Gooze 1.8.0 |
|---|---|---|---|---|
| Changed-line scope | merge base + working tree | merge base (`--git-diff-lines`) | git ref (`--diff`) | merge base (`--diff`) |
| Stable single-mutant rerun | yes (forced fresh + cache) | yes (`--run-mutant-id`) | yes (`--mutant`) | no |
| Persistent incremental cache | package-sound + memoized cov | no | no | file-level |
| Mid-run checkpoint/resume | yes | no | no | no |
| Test-impact selection | covering tests (default) | covering tests (`--per-test`) | covering tests (`--test-selection`) | coverage profile filter |
| Source isolation | `go test -overlay` | `go test -overlay` | temp worktree | `go test -overlay` (default) |
| Timeout policy | adaptive per-test | clean-suite coef | package coef + min/max | fixed seconds (120s default) |
| Memory safety cap | 2 GiB process group (default) | no | opt-in (`--test-memory-limit`) | opt-in Linux only |
| Equivalent-mutant detection | compiler TCE (opt-in) | no | no | no |
| Native sharding | no | no | no | yes (`-s i/n`) |

_Reviewed 2026-12-09 against linked releases (also benchmarked against `Ooze v0.2.0`, `avito-tech/go-mutesting`, `gomu v0.3.0`, and `turango`). Mutator-set equivalence reports: strict superset of ooze v0.2.0 ([uuid](docs/equivalence/ooze/uuid.md)) and equivalent on viable shared mutators to gremlins v0.6.0 ([uuid](docs/equivalence/gremlins/uuid.md), [cobra](docs/equivalence/gremlins/cobra.md))._

### Benchmark Snapshot

Measured on Apple M1 Pro (`go1.27.3`, 10 workers, 3-run Hyperfine means for fast/medium/incremental modes, [`benchmarks/results.md`](benchmarks/results.md)):

**Cross-tool developer loop (`spf13/cobra v1.10.2`, 10 workers):**

| Tool | Cold full run | PR diff (1-line commit) | Warm cached rerun | Single mutant |
|---|---:|---:|---:|---:|
| **gomutants** (28 mutators) | 422.7 s (2,154m) | 4.28 s (5m, **99×**) | 1.15 s (**368×**) | 2.90 s (**146×**) |
| Gremlins 0.8.0 (5 mutators) | 429.6 s (415m) | 2.95 s (1m) | — | **1.72 s** |
| Mutago 2.10.46 (33 mutators) | 326.7 s (2,129m) | 3.26 s (4m) | — | 2.99 s |
| Gooze 1.8.0 (9 mutators) | **297.3 s** (1,369m) | **2.28 s** (2m) | **0.62 s** | — |

In CI, gomutants gates its own multi-package PRs at 100% efficacy and coverage with `--changed-since` in **2m 45s** ([example PR run](https://github.com/gomutants/gomutants/actions/runs/48111920801)), compared to **68+ min** for the full-tree post-merge run ([`.github/workflows/mutation.yml`](.github/workflows/mutation.yml)).

**Cold matched engine comparison** (arithmetic + comparison core, 10 workers, cache off):

| Target | **gomutants** | Mutago 2.10.46 | Gremlins 0.8.0 | Gooze 1.8.0 | Ooze 0.2.0 | go-mutesting (W=1) | turango |
|---|---:|---:|---:|---:|---:|---:|---:|
| `testdata/simple` | 1.83 s | 1.80 s | **1.46 s** | 2.23 s | 1.65 s | 1.80 s | 8.44 s |
| `./internal/mutator` | 6.07 s | **4.94 s** | 5.42 s | 13.32 s¹ | 9.46 s | 9.21 s | 59.34 s |
| `google/uuid v1.6.0` | **7.23 s** | 11.50 s | 20.75 s | 139.97 s¹ | 608.58 s | 75.82 s | 51.93 s |

¹ Gooze tests ~3.3× more comparison mutants per site (`55 ms/tested` on timeout-free `mutator`, `398 ms/tested` with 10 fixed-timeout stalls on `uuid`). On `google/uuid`, `gomutants`'s adaptive per-test timeouts made it **1.59×–84× faster** than every competitor (and **65.5 s** vs **>900 s capped** on Ooze's exact 14-operator set).

See [`benchmarks/results.md`](benchmarks/results.md), [`benchmarks/devloop-results.md`](benchmarks/devloop-results.md), and [`docs/performance.md`](docs/performance.md) for all 8 tools, concurrency scaling, Peak RSS, and reproduction scripts.

## Documentation

- [**Usage & Reference**](docs/usage.md) — all flags, 28 mutators, inline `// gomutants:disable*` directives, call-site exclusion, `--integration`, `--test-flags`, JSON schema & stable IDs, and report formats.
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
