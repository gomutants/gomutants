[![OpenSSF Scorecard](https://api.scorecard.dev/projects/github.com/gomutants/gomutants/badge)](https://scorecard.dev/viewer/?uri=github.com/gomutants/gomutants)
[![codecov](https://codecov.io/gh/gomutants/gomutants/graph/badge.svg?token=XNXMEJDGV2)](https://codecov.io/gh/gomutants/gomutants)
[![Mutation testing badge](https://img.shields.io/endpoint?style=flat&url=https%3A%2F%2Fbadge-api.stryker-mutator.io%2Fgithub.com%2Fgomutants%2Fgomutants%2Fmain)](https://dashboard.stryker-mutator.io/reports/github.com/gomutants/gomutants/main)
[![Quality Gate Status](https://sonarcloud.io/api/project_badges/measure?project=gomutants_gomutants&metric=alert_status)](https://sonarcloud.io/summary/new_code?id=gomutants_gomutants)
[![Security & Static Analysis](https://github.com/gomutants/gomutants/actions/workflows/security.yml/badge.svg?branch=main)](https://github.com/gomutants/gomutants/actions/workflows/security.yml)
[![Go Reference](https://pkg.go.dev/badge/github.com/gomutants/gomutants.svg)](https://pkg.go.dev/github.com/gomutants/gomutants)
[![License: MIT](https://img.shields.io/badge/License-MIT-yellow.svg)](https://opensource.org/licenses/MIT)

# gomutants

**Fast, incremental mutation testing built for real Go codebases.**

Coverage tells you a line ran. **gomutants** tells you whether a test would catch it breaking — **1.6× faster cold** than Gremlins and Mutago on matched packages, and turning a **7-minute** full scan of `spf13/cobra` into **4.2 s** for a PR diff, **3.0 s** to verify a single mutant, and **1.1 s** on a cached rerun ([see benchmarks](#benchmark-snapshot)). Mutations run via `go test -overlay` with per-test routing and a checkpointed cache, so your working tree is never touched.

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

gomutants focuses on the end-to-end development loop. Competitors can be a better fit when their distinct strength is the priority — [Mutago](https://github.com/quality-gates/mutago) for operator breadth or agentic JSON, [Gremlins](https://github.com/go-gremlins/gremlins) for a simpler cold run, [Gooze](https://github.com/gooze-dev/gooze) for native sharding/OCI transport, or [Ooze](https://github.com/gtramontina/ooze) for custom Go-test-embedded viruses.

| Capability | gomutants | Mutago 2.8.1 | Gremlins 0.6.0 | Gooze 1.0.1 |
|---|---|---|---|---|
| Changed-line scope | merge base + working tree | merge base | git ref | none |
| Stable single-mutant rerun | yes (forced fresh) | yes | no | no |
| Persistent incremental cache | mutant/package-aware | no | no | file-level |
| Mid-run checkpoint/resume | yes | no | no | no |
| Test-impact selection | covering tests (default) | covering tests (opt-in) | package / full | companion test file |
| Source isolation | `go test -overlay` | `go test -overlay` | temp worktree | temp copy |
| Timeout policy | adaptive per-test | clean-suite coef | package coef | fixed seconds |
| Equivalent-mutant detection | compiler TCE (opt-in) | no | no | no |
| Report surfaces | JSON, Stryker, HTML, GitHub | JSON, agentic, HTML, GH/GL | JSON, terminal | TUI, YAML, OCI |
| Native sharding | no | no | no | yes |

_Reviewed 2026-08-10 against linked releases. Mutator-set equivalence reports: strict superset of ooze v0.2.0 ([uuid](docs/equivalence/ooze/uuid.md)) and equivalent on viable shared mutators to gremlins v0.6.0 ([uuid](docs/equivalence/gremlins/uuid.md), [cobra](docs/equivalence/gremlins/cobra.md))._

### Benchmark Snapshot

**Development loop** on Apple M1 Pro (10 workers, full default 28-mutator catalog, `benchmarks/devloop.sh`, 3-run Hyperfine means for incremental modes):

| Target (cold full run) | PR diff (`--changed-since`) | Single mutant (`--run-mutant-id`) | Warm cached rerun |
|---|---:|---:|---:|
| `spf13/cobra v1.10.2` (427 s, 2,514 mutants) | **4.23 s** (**101×**) | **2.95 s** (**145×**) | **1.14 s** (**375×**) |
| `./internal/mutator` (65.2 s, 609 mutants) | **2.10 s** (**31×**) | **1.74 s** (**38×**) | **0.64 s** (**102×**) |

In CI, gomutants gates its own multi-package PRs at 100% efficacy and coverage with `--changed-since` in **2m 45s** ([example PR run](https://github.com/gomutants/gomutants/actions/runs/48111920801)), compared to **68+ min** for the full-tree post-merge run ([`.github/workflows/mutation.yml`](.github/workflows/mutation.yml)).

**Cold engine comparison** (10 workers, cache off, `GOTOOLCHAIN=go1.25.7`, 3-run Hyperfine means):

| Scenario | gomutants | Gremlins 0.6.0 | Mutago 2.8.1 | Mutants (g / G / M) |
|---|---:|---:|---:|---:|
| Tiny fixture, default catalogs¹ | 11.01 s | **4.27 s** | 11.33 s | 68 / 20 / 63 |
| Tiny fixture, matched 4 operators | 4.25 s | **3.95 s** | 4.06 s | 18 / 19 / 18 |
| `internal/mutator`, matched 4 operators | **14.22 s** | 23.16 s | 22.22 s | 84 / 89 / 71 |

¹ Default catalogs do different amounts of work. On the medium matched target, gomutants was **1.63× faster** than Gremlins and **1.56× faster** than Mutago (173 ms vs 260 ms / 313 ms per tested mutant).

See [`benchmarks/devloop-results.md`](benchmarks/devloop-results.md), [`benchmarks/results.md`](benchmarks/results.md), and [`docs/performance.md`](docs/performance.md) for full methodology, caveats, and reproduction scripts.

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
