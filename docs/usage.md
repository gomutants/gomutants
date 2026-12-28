# Usage & Reference

```bash
gomutants [flags] <package patterns>
```

`gomutants unleash ./...` is also accepted unchanged for gremlins-compatible scripts.

## Contents

- [PR-Scoped Mode](#pr-scoped-mode)
- [CI Sharding & Merging](#ci-sharding--merging)
- [Baseline / Ratchet Mode](#baseline--ratchet-mode)
- [Re-running a Single Mutant](#re-running-a-single-mutant)
- [Cross-Package Mode](#cross-package-mode)
- [Reports (JSON, Stryker, HTML)](#reports-json-stryker-html)
- [Exit Codes & CI Integration](#exit-codes--ci-integration)
- [Inline Ignore Directives](#inline-ignore-directives)
- [Call-Site Exclusion](#call-site-exclusion)
- [Configuration File](#configuration-file)
- [Mutators & Statuses](#mutators--statuses)
- [Speeding Up Property-Based Suites](#speeding-up-property-based-suites)
- [All Flags](#all-flags)

---

## PR-Scoped Mode

`--changed-since <ref>` scopes a run to mutants on lines added or modified since the merge base of `<ref>` and `HEAD`:

```bash
# CI: gate every PR on changed lines only
gomutants --changed-since origin/main ./...

# Local: check changes since the last commit
gomutants --changed-since HEAD~1 ./...
```

- Uses `git diff --unified=0 --merge-base <ref>` so branches behind their base do not fail on unrelated commits that landed on the base branch.
- Includes uncommitted working-tree edits to tracked files. Brand-new untracked files are invisible to `git diff` until staged (`git add`).
- Fails with a hint rather than silently widening scope if no common ancestor is reachable (typically a shallow clone — set `fetch-depth: 0` on `actions/checkout`).
- Combine with `--threshold-efficacy 100` to fail on any `LIVED` mutant on changed lines. See [`.github/workflows/mutation.yml`](../.github/workflows/mutation.yml) for a full PR + post-merge setup.

---

## CI Sharding & Merging

Split large full-tree (or large PR) runs across parallel CI jobs with `--shard` (`-s`) and aggregate the outputs into a single report and quality gate with `gomutants merge`:

```bash
# Run 4 shards in parallel (e.g., across a CI matrix)
gomutants -s 1/4 -o shard-1.json --stryker-output stryker-1.json --cache cache-1.json ./...
gomutants -s 2/4 -o shard-2.json --stryker-output stryker-2.json --cache cache-2.json ./...
gomutants -s 3/4 -o shard-3.json --stryker-output stryker-3.json --cache cache-3.json ./...
gomutants -s 4/4 -o shard-4.json --stryker-output stryker-4.json --cache cache-4.json ./...

# Merge all shards into unified reports, cache, and threshold/baseline gate
gomutants merge \
  -o mutation-report.json \
  --stryker-in stryker-1.json,stryker-2.json,stryker-3.json,stryker-4.json \
  --stryker-output stryker-report.json \
  --html-output mutation-report.html \
  --cache-in cache-1.json,cache-2.json,cache-3.json,cache-4.json \
  --cache-out .gomutants-cache.json \
  --threshold-efficacy 100 \
  --threshold-mcover 100 \
  --annotations=github \
  shard-1.json shard-2.json shard-3.json shard-4.json
```

### How partitioning works

- **Contiguous mutant-level slicing:** Discovered post-filter mutants are sorted in a machine-independent total order `(Pkg, RelFile, Line, Col, Type, EndOffset, Replacement, StableID)` and split into `TOTAL` balanced contiguous chunks (`±1` mutant). Because partitioning happens before coverage and caching, flaky tests or per-runner cache differences never shift shard boundaries.
- **Single-package & multi-package friendly:** Works even on a single-package repository, while preserving package locality so each shard prunes `collectCoverage`, `measureBaseline`, and `buildTestMap` to only the packages containing its mutants (and skips setup completely for empty shards when `INDEX > mutant_count`).
- **Exact parity:** Suppressions (`// gomutants:disable*` and `--exclude-calls`) are partitioned alongside mutants so summed counts match an unsharded run. Sharded JSON reports carry `shard`, `shard_scope`, and `suppressed_ids` metadata that `gomutants merge` validates and strips from the final merged report.
- **CLI-only & conflicts:** `--shard` is CLI-only (cannot be set in `.gomutants.yml`) and conflicts with `--run-mutant-id` and `--baseline-update` (exit `2`). Pass `--baseline-update` to `gomutants merge` instead.

### `gomutants merge` flags

| Flag | Default | Description |
|---|---|---|
| `-o`, `--output` | `mutation-report.json` | Merged JSON report output path |
| `--stryker-in` | | Shard Stryker v2 JSON files to merge (repeatable or comma-separated) |
| `--stryker-output` | | Write merged Stryker v2 JSON report (requires `--stryker-in`) |
| `--html-output` | | Write merged self-contained HTML report (requires `--stryker-in`) |
| `--cache-in` | | Shard `.gomutants-cache.json` files to merge (repeatable or comma-separated) |
| `--cache-out` | | Write merged incremental cache file (requires `--cache-in`) |
| `--annotations` | | Emit annotations for non-baselined `LIVED` mutants (`github`) |
| `--threshold-efficacy` | `0` | Minimum `KILLED/(KILLED+LIVED)` `%`; below → exit `10` |
| `--threshold-mcover` | `0` | Minimum `(KILLED+LIVED)/(KILLED+LIVED+NOT_COVERED)` `%`; below → exit `11` |
| `--baseline` | | Committed baseline file; exit `10` only on new survivors |
| `--baseline-update` | `false` | Bootstrap or ratchet `--baseline` from the merged run |
| `--baseline-force` | `false` | With `--baseline-update`, accept new survivors / renamed functions |
| `--allow-incomplete` | `false` | Allow merging a partial shard set (treats baseline check as partial scope and disables `--baseline-update`) |
| `-q`, `--quiet` | `false` | Print only the final summary on stdout |

By default, `gomutants merge` fails if any shard in `1..TOTAL` is missing, duplicated, from a different `go_module`, or run with different targets/filters (`shard_scope`), or if any mutant ID appears twice. Merged `elapsed_time` reports `max(shard.ElapsedTime)` (parallel wall-clock critical path).

### GitHub Actions matrix recipe

```yaml
jobs:
  mutate:
    runs-on: ubuntu-latest
    strategy:
      fail-fast: false
      matrix:
        shard: [1, 2, 3, 4]
    steps:
      - uses: actions/checkout@v6
      - uses: actions/cache@v4
        with:
          path: .gomutants-cache.json
          key: gomutants-${{ hashFiles('go.sum') }}-${{ github.sha }}
          restore-keys: gomutants-${{ hashFiles('go.sum') }}-
      - uses: gomutants/gomutants@latest
        with:
          shard: ${{ matrix.shard }}/4
          output: shard-${{ matrix.shard }}.json
          args: --stryker-output stryker-${{ matrix.shard }}.json ./...
      - uses: actions/upload-artifact@v7
        if: always()
        with:
          name: mutation-shard-${{ matrix.shard }}
          path: |
            shard-${{ matrix.shard }}.json
            stryker-${{ matrix.shard }}.json
            .gomutants-cache.json

  merge:
    needs: mutate
    runs-on: ubuntu-latest
    steps:
      - uses: actions/download-artifact@v7
        with:
          pattern: mutation-shard-*
          path: shards
      - uses: actions/setup-go@v7
        with:
          go-version: stable
      - run: go install github.com/gomutants/gomutants@latest
      - run: |
          gomutants merge \
            -o mutation-report.json \
            --stryker-in shards/mutation-shard-1/stryker-1.json,shards/mutation-shard-2/stryker-2.json,shards/mutation-shard-3/stryker-3.json,shards/mutation-shard-4/stryker-4.json \
            --stryker-output stryker-report.json \
            --html-output mutation-report.html \
            --cache-in shards/mutation-shard-1/.gomutants-cache.json,shards/mutation-shard-2/.gomutants-cache.json,shards/mutation-shard-3/.gomutants-cache.json,shards/mutation-shard-4/.gomutants-cache.json \
            --cache-out .gomutants-cache.json \
            --threshold-efficacy 100 \
            --annotations=github \
            shards/mutation-shard-*/shard-*.json
```

---

## Baseline / Ratchet Mode

For legacy repositories with existing surviving mutants (<100% efficacy), commit a schema-versioned baseline file of known survivors so CI fails (**exit `10`**) only on **new** survivors while ratcheting legacy debt downward over time:

```bash
# 1. Bootstrap the baseline from current survivors and commit it
gomutants --baseline .gomutants-baseline.json --baseline-update ./...

# 2. Gate CI runs against the committed baseline (exits 10 only on new survivors)
gomutants --baseline .gomutants-baseline.json ./...

# 3. After adding tests that kill old survivors, ratchet the baseline smaller
gomutants --baseline .gomutants-baseline.json --baseline-update ./...

# 4. Explicitly accept new survivors into an existing baseline
gomutants --baseline .gomutants-baseline.json --baseline-update --baseline-force ./...
```

Key behaviors:

- **Ratchet safety:** `--baseline-update` creates a missing baseline or shrinks an existing one as survivors are killed, proven equivalent, or deleted — while preserving entries that temporarily become `NOT COVERED` (e.g. under `--test-flags '-short'` or coverage regressions). It **refuses to rewrite** (exit `10`) on new survivors or renamed functions unless `--baseline-force` is also passed (unambiguous same-declaration ID shifts can refresh without `--baseline-force`). It also refuses to update on interrupted runs or runs with `INFRA ERROR` mutants, and cannot be combined with `--dry-run`, `--run-mutant-id`, or `--changed-since` (exit `2`).
- **Narrow scope updates:** Running `--baseline-update ./pkg/a` against a `./...` baseline updates `pkg/a` and prunes deleted/excluded files while preserving entries for existing files outside the target package pattern. Similarly, `--only` and `--disable` preserve baseline entries for mutator types outside the enabled set.
- **Conservative ID-churn handling:** Baseline entries use function-anchored [Stable mutant IDs](#stable-mutant-ids) plus whitespace-normalized tokens (omitting multi-line block bodies for `BRANCH_*` and `SELECT_*` removal mutators so formatting and unrelated inner edits never invalidate entries) without line numbers or timestamps. When an orphaned baseline entry matches a single unmatched survivor after an ID-churn event — same-function `ordinal-shift`, `repeated-decl-shift` (inserted/removed `func init()`), or `function-renamed` (renamed function / receiver change) — check mode still treats it as **new** (exit `10`) with a stderr diagnostic naming both IDs so regressions can never silently pass CI. `--baseline-update` refreshes unambiguous same-declaration shifts (`ordinal-shift`, `repeated-decl-shift`), while `function-renamed` pairings and any ambiguous match require `--baseline-force`.
- **Reports & annotations:** `mutation-report.json` keeps `test_efficacy` and `mutants_lived` unchanged for backward compatibility, adding a top-level `baseline` summary and `baselined: true` on matched `LIVED` entries. `--annotations=github` skips `baselined: true` entries so legacy survivors do not hide new PR regressions.
- **Configuration:** Set `baseline: .gomutants-baseline.json` in `.gomutants.yml` (override with `--baseline=""` on the CLI to disable for one run). `--baseline-update` and `--baseline-force` are CLI-only. When using the GitHub Action (`gomutants/gomutants`), set `threshold-efficacy: ""` alongside `baseline: .gomutants-baseline.json` so the action's default `100`% overall efficacy gate does not fail on baselined survivors.

---

## Re-running a Single Mutant

`--run-mutant-id` narrows a run to one mutant by its stable `id` (or unique prefix) from a prior report:

```bash
# 1. Pick a survivor's id from a report
gomutants -o report.json ./...
jq -r '.files[].mutations[] | select(.status == "LIVED") | .id' report.json

# 2. Write a test, then verify just that mutant
gomutants --run-mutant-id 'internal/cli/cli.go:parseArgs:CONDITIONALS_BOUNDARY#2' \
  --threshold-efficacy 100 ./...
```

Key behaviors:

- **Exact match wins over prefix** (e.g. `#1` vs `#10`). An ambiguous prefix, unknown ID, ID dropped by another filter (`// gomutants:disable`, `--exclude-calls`, `--changed-since`), or combining with `--dry-run` exits **2**.
- **Pre- and post-coverage validation:** The ID is resolved before coverage/baseline runs so typos fail fast, and re-checked afterward; if the file changed mid-run so the ID no longer matches, the run exits **1**.
- **Cache is bypassed for that mutant** so you get a fresh verdict, which is then written back to the cache.
- **Setup still runs** (coverage, baseline, per-test map); the time saving is running 1 mutant instead of *N*.
- **Missing verdict exits 1, not 0:** If the mutant resolves to `NOT COVERED`, `NOT VIABLE`, `TIMED OUT`, `EQUIVALENT`, or `INFRA ERROR`, the command exits `1` rather than passing an empty threshold denominator. Treat only exit `0` as a confirmed kill (exit `10` means `LIVED`).
- **CLI-only:** There is deliberately no `run-mutant-id` config key.

---

## Cross-Package Mode

By default, each mutant runs only against covering tests in **its own package**. That is fast and surfaces weak unit tests directly.

For architectures that intentionally assert behavior across package boundaries (thin wiring packages, generated code, black-box/E2E suites), pass `--integration`:

```bash
gomutants --integration ./...
```

What it does:

- Computes the reverse-dependency closure of the target packages (every package whose imports or test imports reach a target) and widens coverage collection and per-test builds to that set.
- Pins `-coverpkg` to the target packages (combining `--integration` with `--coverpkg` is an error).
- Runs each covering package's tests in its own `go test` invocation, short-circuiting on the first kill.
- Re-checks survivors against the full suite of every package whose test binary links the mutant's package.

Trade-offs:

- **Slower** due to the wider closure, `-coverpkg` instrumentation, and broader cache invalidation across linked test suites.
- **Scores are not directly comparable** to per-package runs because mutants flip from `LIVED`/`NOT COVERED` to `KILLED`. Pick one mode per CI gate.

---

## Reports (JSON, Stryker, HTML)

### JSON report

Written by default to `mutation-report.json` (`-o` / `--output`). Compatible with the gremlins JSON schema:

```json
{
  "go_module": "github.com/example/project",
  "test_efficacy": 100,
  "mutations_coverage": 97.16,
  "mutants_total": 792,
  "mutants_killed": 772,
  "mutants_lived": 0,
  "mutants_not_viable": 0,
  "mutants_not_covered": 20,
  "mutants_suppressed": 5,
  "elapsed_time": 159.84,
  "files": [...]
}
```

Per-mutant entry under `files[].mutations[]`:

```json
{
  "id": "internal/runner/pool.go:(*Pool).dispatch:CONDITIONALS_BOUNDARY#2",
  "type": "CONDITIONALS_BOUNDARY",
  "status": "LIVED",
  "line": 142,
  "column": 9,
  "original": "<",
  "replacement": "<="
}
```

Optional top-level counters (omitted when zero):

- `mutants_suppressed`: dropped by `// gomutants:disable*` or `--exclude-calls`; excluded from all other counts. `mutants_suppressed_by_calls` breaks out the `--exclude-calls` share of that total.
- `mutants_equivalent`: survivors proven equivalent by `--detect-equivalent`. Included in `mutants_total`, excluded from `test_efficacy`.
- `mutants_infra_error`: mutants with recognized environmental resource or I/O failures. Included in `mutants_total` and `mutations_coverage`, excluded from `test_efficacy`, and never cached. When non-zero, gomutants logs a stderr warning before evaluating thresholds. (Mapped to `RuntimeError` in Stryker/HTML reports.)

#### Stable mutant IDs

Each mutant's `id` has the form `file:function:TYPE#n` (reused as the mutant `id` in Stryker and HTML reports):

- `file` is relative to the module root (independent of which package patterns were passed, unlike gremlins-compatible `file_name`).
- `function` is the enclosing declaration (`(*T).Method` for methods, empty for package-level declarations, enclosing function for closures).
- `n` counts same-type mutants in source order within that `(file, function)`.

Because IDs anchor on the enclosing function rather than line numbers, they survive edits elsewhere in the file (adding imports, reformatting, editing neighboring functions). An ID changes only when:

- the file is renamed or moved;
- the enclosing function is renamed or its receiver type changes;
- a same-type mutation point is added/removed earlier in the same function (or earlier at package level for empty-function IDs);
- another declaration rendering to the same name (in practice, another `func init()`) is added/removed earlier in the file. Multiple `init` declarations get occurrence suffixes (`init`, `init~2`, `init~3`) in source order so they don't share a counter; inserting a new `init()` above existing ones shifts their suffixes.

### Stryker-format reports

```bash
gomutants --stryker-output stryker-report.json ./...
```

Writes a [mutation-testing-elements v2](https://github.com/stryker-mutator/mutation-testing-elements) report alongside the default JSON. Use it with `<mutation-test-report-app>` or upload it to the [Stryker Dashboard](https://stryker-mutator.io/docs/General/dashboard/) for hosted history and a mutation-score badge:

```bash
curl -X PUT \
  -H "X-Api-Key: $STRYKER_DASHBOARD_KEY" \
  -H "Content-Type: application/json" \
  --data @stryker-report.json \
  "https://dashboard.stryker-mutator.io/api/reports/github.com/<org>/<repo>/<branch-or-sha>"
```

### HTML reports

```bash
gomutants --html-output mutation-report.html ./...
```

Writes a single self-contained HTML file bundling `<mutation-test-report-app>` and report data — opens in any browser with no server or network access. Useful for local review, CI artifacts, and air-gapped environments.

---

## Exit Codes & CI Integration

| Exit code | Meaning |
|---|---|
| `0` | Success |
| `1` | Runtime, build, target, or single-mutant missing-verdict error, or an interrupted run (partial report is still written; thresholds are skipped) |
| `2` | Usage or configuration error (unknown/invalid flags, conflicting options, invalid config) |
| `10` | Below `--threshold-efficacy` (gremlins-compat), or new surviving mutant(s) absent from `--baseline` (or refused `--baseline-update`) |
| `11` | Below `--threshold-mcover` (gremlins-compat) |

```bash
gomutants --threshold-efficacy 80 --threshold-mcover 90 ./...
```

Formulas:

- `test_efficacy = killed / (killed + lived)` — excludes `not_viable`, `not_covered`, `timed_out`, `equivalent`, and `infra_error`.
- JSON `mutations_coverage = (mutants_total - mutants_not_covered) / mutants_total` — keeps `infra_error` visible in run-level coverage.
- `--threshold-mcover` gate uses gremlins-compatible `(killed + lived) / (killed + lived + not_covered)`.

---

## Inline Ignore Directives

Annotate Go source with `// gomutants:disable*` comments to drop specific mutants from the run (they leave all status buckets and denominators and are counted in `mutants_suppressed`). For project-wide policies like ignoring loggers, prefer [Call-Site Exclusion](#call-site-exclusion).

```go
// Same line
return a + b // gomutants:disable
return a + b // gomutants:disable ARITHMETIC_BASE reason="commutative"
return a + b // gomutants:disable ARITHMETIC_BASE,INVERT_NEGATIVES

// Next non-blank, non-comment line
// gomutants:disable-next-line CONDITIONALS_NEGATION reason="branch always taken in prod"
if debugMode { ... }

// Entire function (must be the function's doc-comment)
// gomutants:disable-func reason="generated code"
func gen() { ... }

// Regexp (anywhere in the file; matches line source text)
// gomutants:disable-regexp ^\s*log\. reason="logging is not behaviour"
```

<details>
<summary>Grammar and edge cases</summary>

```text
DIRECTIVE  = "// gomutants:" KIND [ WS PATTERN ] [ WS MUTATORS ] [ WS "reason=" QUOTED ]
KIND       = "disable" | "disable-next-line" | "disable-func" | "disable-regexp"
PATTERN    = present only for "disable-regexp"; first whitespace-delimited token, RE2 syntax
MUTATORS   = ( MUTATOR ("," MUTATOR)* ) | "*"   // upper-case names; "*" = all
QUOTED     = any Go-quoted string ("...", `...`, or 'c')
```

- Omitting `MUTATORS` or supplying `*` suppresses every mutator at the target.
- `reason="..."` is optional; printed to stderr under `--verbose`.
- Unknown mutator names emit a stderr warning and are skipped; if *every* named mutator is unknown, the directive is dropped so a typo cannot silently suppress everything.
- Misplaced `disable-func`, invalid `disable-regexp`, or trailing `disable-next-line` emit a warning and are ignored.
- Whitespace inside `disable-regexp` patterns is unsupported (use `\s`).
- Multiple `// gomutants:` directives on one physical line are unsupported; combine with `disable A,B` or `*`.

</details>

---

## Call-Site Exclusion

Operators inside logging or telemetry calls rarely have test assertions and produce unkillable survivors. `--exclude-calls` drops mutants inside matching calls before testing (counted in `mutants_suppressed` and `mutants_suppressed_by_calls`).

**On by default for Go's standard-library logging:**

```text
log.Print*   log.Output
slog.Debug*  slog.Info*  slog.Warn*  slog.Error*  slog.Log*
```

Your entries extend the built-ins unless `--exclude-calls-defaults=false`:

```yaml
# .gomutants.yml
exclude-calls:
  - "*.Debug"          # any receiver's Debug method
  - "metrics.*"        # a whole package
  - "tracer.Record"    # one exact call
```

```bash
gomutants --exclude-calls 'log.Print*,*.Debug' ./...
gomutants --exclude-calls 'mylog.*' --exclude-calls-defaults=false ./...
```

Patterns are anchored **globs** where `*` is the only wildcard (`log.Print` matches only `log.Print`; `log.Print*` also matches `log.Printf`/`log.Println`).

<details>
<summary>Selector matching rules and defaults</summary>

| Call | Rendered selector | Matched by |
|---|---|---|
| `log.Printf(…)` | `log.Printf` | `log.Print*`, `log.*` |
| `logger.Debug(…)` | `logger.Debug` | `*.Debug` |
| `s.log.Errorf(…)` | `s.log.Errorf` | `*.Errorf` |
| `getLogger().Info(…)` | `_.Info` | `*.Info` (unnamed receiver) |
| `println(…)` | `println` | `println` |

- Suppresses the entire call expression — including `STATEMENT_REMOVE` on a bare `log.Printf(...)`, `DEFER_REMOVE` / `GOROUTINE_REMOVE` on `defer` / `go` calls, and nested arguments.
- `log.Fatal*`, `log.Panic*`, `slog.New`, `slog.SetDefault`, and `slog.With` are **not** excluded by default because they exit, panic, or mutate configuration.
- Method-shaped globs like `*.Info` or `*.Error` are not defaults because they match domain methods and `err.Error()`.
- Matching is purely syntactic (no type resolution): aliased imports match their alias, and a local variable named `log` matches `log.*`.
- All-asterisk patterns (e.g. `*`) are rejected.

</details>

---

## Configuration File

gomutants auto-loads `.gomutants.yml` from the project root (or `--config <path>`). Priority is **built-in defaults < config file < CLI flags**.

See [`.gomutants.yml.example`](../.gomutants.yml.example) for every supported key, default value, and comment.

---

## Mutators & Statuses

Run `gomutants --list-mutators` to print the authoritative catalog for your installed binary (works without a Go module or config file):

```console
$ gomutants --list-mutators | grep RETURN
RETURN_ERROR_NIL            Swallow a propagated error            return nil, err -> return nil, nil
RETURN_FALSE                Force a boolean return false          return x > 0 -> return false
RETURN_TRUE                 Force a boolean return true           return x > 0 -> return true
RETURN_ZERO                 Return the zero value instead         return count -> return 0
```

### Mutator catalog (34 total)

**Token-level (17):**

| Type | Description | Example |
|---|---|---|
| `ARITHMETIC_BASE` | Swap arithmetic operators | `+` <-> `-`, `*` <-> `/`, `%` <-> `*` |
| `CONDITIONALS_BOUNDARY` | Relax/tighten boundaries | `<` <-> `<=`, `>` <-> `>=` |
| `CONDITIONALS_NEGATION` | Negate comparisons | `==` <-> `!=`, `<` <-> `>=`, `>` <-> `<=` |
| `INCREMENT_DECREMENT` | Swap increment/decrement | `++` <-> `--` |
| `INVERT_NEGATIVES` | Invert negation | `-x` -> `+x`, `a - b` -> `a + b` |
| `INVERT_ASSIGNMENTS` | Swap arithmetic compound assignments | `+=` <-> `-=`, `*=` <-> `/=`, `%=` -> `*=` |
| `INVERT_BITWISE` | Swap bitwise binary operators | `&` <-> `\|`, `^` -> `&`, `<<` <-> `>>` |
| `INVERT_BITWISE_ASSIGNMENTS` | Swap bitwise compound assignments | `&=` <-> `\|=`, `^=` -> `&=`, `<<=` <-> `>>=` |
| `INVERT_LOGICAL` | Swap logical operators | `&&` <-> `\|\|` |
| `INVERT_LOOP_CTRL` | Swap loop control | `break` <-> `continue` |
| `REMOVE_SELF_ASSIGNMENTS` | Drop op from compound assignment | `x += y` -> `x = y` |
| `REMOVE_LOGICAL_NOT` | Drop `!` from a logical negation | `if !ok` -> `if ok` |
| `ERRORF_WRAP` | Downgrade the error-wrapping verb | `fmt.Errorf("load: %w", err)` -> `fmt.Errorf("load: %v", err)` |
| `INTEGER_INCREMENT` | Increment integer literal | `42` -> `43`, `0xFF` -> `256` |
| `INTEGER_DECREMENT` | Decrement integer literal | `42` -> `41`, `0` -> `-1` |
| `FLOAT_INCREMENT` | Increment float literal | `1.5` -> `2.5`, `0.0` -> `1.0` |
| `FLOAT_DECREMENT` | Decrement float literal | `1.5` -> `0.5`, `1e2` -> `99.0` |

Notes:
- `ERRORF_WRAP` preserves `err.Error()` and breaks only the unwrap chain (`errors.Is`/`errors.As`). Matching is syntactic on any `Errorf` selector.
- `REMOVE_LOGICAL_NOT` skips negated comparisons (`!(a == b)`) to avoid duplicating `CONDITIONALS_NEGATION`.

**Block-level (7):**

| Type | Description | Example |
|---|---|---|
| `BRANCH_IF` | Empty if/else-if body | `if x { doStuff() }` -> `if x { _ = 0 }` |
| `BRANCH_ELSE` | Empty else body | `else { doStuff() }` -> `else { _ = 0 }` |
| `BRANCH_CASE` | Empty case body | `case 1: doStuff()` -> `case 1: _ = 0` |
| `EXPRESSION_REMOVE` | Remove boolean operand | `a && b` -> `true && b` / `a && true` |
| `STATEMENT_REMOVE` | Remove statement effect | `x = expr` -> `_ = expr`, `f()` -> `_ = 0` |
| `LOOP_CONDITION` | Force for-loop condition to false | `for i := 0; i < n; i++ {}` -> `for i := 0; false; i++ {}` |
| `RANGE_BREAK` | Insert early break in for…range body | `for _, v := range xs { f(v) }` -> `for _, v := range xs { break; f(v) }` |

**Return values (4):**

Each return slot is claimed by at most one mutator based on the declared signature type:

| Type | Description | Example |
|---|---|---|
| `RETURN_ERROR_NIL` | Swallow a propagated error | `return nil, err` -> `return nil, nil` |
| `RETURN_ZERO` | Return the zero value instead | `return count` -> `return 0`, `return name` -> `return ""`, `return d` -> `return *new(time.Duration)` |
| `RETURN_TRUE` | Force a boolean return true | `return x > 0` -> `return true` |
| `RETURN_FALSE` | Force a boolean return false | `return x > 0` -> `return false` |

Tip: `RETURN_ZERO` on bare formatting helpers (`return fmt.Sprintf(...)`) can be dropped with `--exclude-calls 'fmt.Sprintf'` rather than asserting exact wording.

**Go-idiomatic (6):**

| Type | Description | Example |
|---|---|---|
| `GOROUTINE_REMOVE` | Drop `go` keyword to run synchronously | `go f()` -> `f()` |
| `DEFER_REMOVE` | Drop `defer` keyword to run immediately | `defer f()` -> `f()` |
| `SELECT_CASE_REMOVE` | Remove a `select` case clause | `select { case <-a: f(); case <-b: g() }` -> `select { case <-b: g() }` |
| `SELECT_DEFAULT_REMOVE` | Remove the `select` default clause | `select { case <-a: f(); default: g() }` -> `select { case <-a: f() }` |
| `CONTEXT_NIL` | Replace `context.Context` argument with `nil` | `f(ctx)` -> `f(nil)`, `f(context.Background())` -> `f(nil)` |
| `ERROR_GUARD` | Force an error nil-check constant | `if err == nil` -> `if true`, `if err != nil { ... } else` -> `if false` |

Notes:
- `DEFER_REMOVE` skips zero-argument `.Unlock()` and `.RUnlock()` calls (including `defer func() { mu.Unlock() }()`), whose eager execution is unobservable in non-racy unit tests.
- `SELECT_CASE_REMOVE` and `SELECT_DEFAULT_REMOVE` skip single-clause `select` statements (avoiding unconditional `select {}` deadlocks) and clauses holding the sole reference to an outer label (avoiding unused-label compile errors).
- `CONTEXT_NIL` and `ERROR_GUARD` use single-file lexical scope tracking (handling aliased `"context"` imports and shadowed variables/types) without full-module type loading.
- `CONTEXT_NIL` skips the parent argument of stdlib `context` functions (`WithCancel`, `WithTimeout`, `WithValue`, `WithoutCancel`, `AfterFunc`, `Cause`, etc.) that unconditionally panic on `nil`.
- `ERROR_GUARD` skips bare `if err != nil { ... }` without an `else` branch (when the operand is not a call) because `BRANCH_IF` already produces an identical mutation; it still mutates `if err == nil`, `if err != nil { ... } else { ... }`, and `if x.Err() != nil`.

### Mutant statuses

| Status | Meaning |
|---|---|
| `KILLED` | Test failed (or panicked) — mutant detected |
| `LIVED` | Tests passed — **test gap** |
| `NOT COVERED` | No test covers the mutated line |
| `NOT VIABLE` | Mutation does not compile (excluded from efficacy) |
| `TIMED OUT` | Test execution exceeded its deadline or memory cap (excluded from efficacy; see [Memory Cap & OOM Handling](how-it-works.md#memory-cap--oom-handling)) |
| `EQUIVALENT` | Proven equivalent by `--detect-equivalent` TCE pass (excluded from efficacy) |
| `INFRA ERROR` | Host resource or I/O failure prevented a reliable verdict, including mutant builds killed by `--memory-cap` or suites exceeding 4× the cap cleanly (excluded from efficacy, never cached) |

---

## Speeding Up Property-Based Suites

Property-based tests re-run all iterations (often 100+) for every mutant on a covered line. Use `--test-flags` to pass `-short` or a framework iteration flag to the inner `go test` invocations:

```bash
gomutants --changed-since main --test-flags '-short' ./...
```

How `--test-flags` behaves:

- **Scoped to test phases:** Reaches per-mutant runs, coverage collection, baseline timing, and the per-test coverage map (with build flags like `-race`/`-tags` split to `go test -c` and `go list -test` under `--integration`/`--coverpkg`, and test flags sent to the binary). Unlike `GOFLAGS`, it will not leak silently into `go list` or bypass managed-flag guards.
- **Narrows coverage intentionally:** Tests skipped by `-short` are not recorded as covering, so their lines report as `NOT COVERED` instead of false `LIVED` survivors.
- **Part of the cache key:** Changing `--test-flags` (including flag order, since flags can interact) starts a separate cache generation so fast pre-push runs never pollute full scoring runs. Whitespace-only differences are ignored.
- **Adaptive timeouts stay accurate:** Per-test timings run with the same flags, so deadlines scale with `-short` or `-race`.
- **Placed after the package argument:** Allows custom test-binary flags (e.g. `-rapid.checks=100`) without confusing `go test`'s package list parsing.
- **Managed flags are rejected:** Before an `-args` boundary, flags owned by gomutants (`-overlay`, `-run`, `-timeout`, `-coverprofile`, `-coverpkg`, `-c`, `-o`, `-exec`) are rejected; their `-test.*` spellings are rejected everywhere (including after `-args`).
- **`-args` boundary:** Supported when a custom test-binary flag shares a name with a Go flag (e.g. `--test-flags '-race -args -x'`). If the token immediately before `-args` or `--` is a flag without an inline `=`, gomutants declines to treat it as a boundary so `-bench -args -overlay=...` cannot smuggle a managed flag; write `-bench=. -args ...` inline if needed.

---

## All Flags

| Flag | Short | Default | Description |
|---|---|---|---|
| `--workers` | `-w` | NumCPU | Parallel workers |
| `--test-cpu` | | `0` | Value for `-test.cpu` per mutant; `0` inherits `GOMAXPROCS` |
| `--timeout-coefficient` | | `10` | Multiplier on baseline test time for the global timeout ceiling (and per-mutant timeout when `--adaptive-timeout=false`) |
| `--adaptive-timeout` | | `true` | Size each mutant's timeout from recorded per-test durations; `=false` uses the global ceiling |
| `--timeout-margin` | | `3.0` | Adaptive multiplier: `clamp(sum(selected test durations) × margin, --timeout-min, global ceiling)` |
| `--timeout-min` | | `2s` | Floor for per-mutant adaptive timeouts |
| `--coverpkg` | | | Forwarded to `go test -coverpkg` |
| `--tags` | | | Comma-separated build tags forwarded as `-tags` to inner `go list` / `go test` calls |
| `--test-flags` | | | Whitespace-separated, repeatable flags forwarded to inner `go test` runs (part of cache key; see [above](#speeding-up-property-based-suites)) |
| `--memory-cap` | | `2GiB` | Per-mutant process-group memory cap (`64MiB`–`1024GiB`, or `off`); builds over cap → `INFRA ERROR`, test runs → `TIMED OUT` (auto-raised up to 4× for heavy suites). No effect on Windows; not recorded in cache. See [How It Works](how-it-works.md#memory-cap--oom-handling) |
| `--output` | `-o` | `mutation-report.json` | JSON report output path |
| `--config` | | `.gomutants.yml` | Config file path |
| `--disable` | | | Comma-separated mutator types to disable |
| `--only` | | | Comma-separated mutator types to run exclusively |
| `--exclude-files` | | | Comma-separated unanchored regexps against module-relative paths; matched files are skipped before parsing |
| `--exclude-calls` | | | Comma-separated anchored selector globs (`*` wildcard) extending the built-in stdlib-logging set |
| `--exclude-calls-defaults` | | `true` | Apply built-in stdlib-logging `--exclude-calls` set; `=false` drops built-ins |
| `--changed-since` | | | Scope to lines changed vs the merge base of `<ref>` and `HEAD` |
| `--shard` | `-s` | | Run shard `INDEX/TOTAL` (1-based, e.g. `1/4`) for parallel CI jobs; merge outputs with `gomutants merge` (CLI-only) |
| `--run-mutant-id` | | | Run only the mutant with this stable `id` (or unique prefix); bypasses cache for that mutant |
| `--cache` | | `.gomutants-cache.json` | Incremental cache path; `off` disables caching |
| `--baseline` | | | Path to committed baseline file of known survivors; exit `10` only on new survivors |
| `--baseline-update` | | `false` | Create or ratchet the `--baseline` file (refreshes unambiguous same-declaration ID shifts); refuses new survivors and renamed functions unless `--baseline-force` is set (CLI-only) |
| `--baseline-force` | | `false` | With `--baseline-update`, allow overwriting the baseline even when new survivors exist (CLI-only) |
| `--checkpoint-interval` | | `10s` | Mid-run cache flush cadence (`0` disables periodic flushing; ignored when `--cache=off`) |
| `--detect-equivalent` | | `false` | Recompile survivors with `-gcflags=-S` to reclassify assembly-identical mutants as `EQUIVALENT` |
| `--integration` | | `false` | Route mutants to covering tests in any importing package (conflicts with `--coverpkg`) |
| `--annotations` | | | Emit `LIVED` annotations (`github` workflow-command warnings on stdout) |
| `--stryker-output` | | | Write Stryker `mutation-testing-elements` v2 JSON report to this path |
| `--html-output` | | | Write self-contained interactive HTML report to this path |
| `--threshold-efficacy` | | `0` | Minimum `KILLED/(KILLED+LIVED)` `%`; below → exit `10` (`0` disables) |
| `--threshold-mcover` | | `0` | Minimum `(KILLED+LIVED)/(KILLED+LIVED+NOT_COVERED)` `%`; below → exit `11` (`0` disables) |
| `--dry-run` | | `false` | List discovered mutants without executing tests |
| `--verbose` | `-v` | `false` | Stream each mutant as tested (mutually exclusive with `--quiet`) |
| `--quiet` | `-q` | `false` | Print only the final summary on stdout; warnings still go to stderr |
| `--list-mutators` | | `false` | Print all registered mutators with descriptions and examples, then exit |
| `--version` | | | Print version and exit |
