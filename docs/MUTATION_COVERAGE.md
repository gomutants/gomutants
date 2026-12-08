# Mutation Coverage

Status of gomutants's self-mutation test.

- **Test efficacy** = `killed / (killed + lived)` (`not_viable`, `not_covered`,
  `timed_out`, `equivalent`, and `infra_error` are excluded from the
  denominator).
- **Mutant coverage** (`--threshold-mcover`) =
  `(killed + lived) / (killed + lived + not_covered)`.

## Current Status

gomutants enforces **100% test efficacy** and **100% mutant coverage** with
**zero inline suppression directives** (`// gomutants:disable*`) across all
**12 packages** in the repository:

| Package | Scope | Efficacy | Mutant Coverage | Inline Suppressions |
|---|---|---:|---:|---:|
| `.` (root CLI / pipeline) | fast unit suites (`--test-flags=-short`) | 100% | 100% | 0 |
| `./internal/cache` | full package | 100% | 100% | 0 |
| `./internal/config` | full package | 100% | 100% | 0 |
| `./internal/coverage` | full package | 100% | 100% | 0 |
| `./internal/discover` | full package | 100% | 100% | 0 |
| `./internal/gotest` | full package | 100% | 100% | 0 |
| `./internal/mutator` | full package | 100% | 100% | 0 |
| `./internal/patch` | full package | 100% | 100% | 0 |
| `./internal/proctree` | full package | 100% | 100% | 0 |
| `./internal/report` | full package | 100% | 100% | 0 |
| `./internal/runner` | full package | 100% | 100% | 0 |
| `./internal/tce` | full package | 100% | 100% | 0 |

## CI Enforcement

[`.github/workflows/mutation.yml`](../.github/workflows/mutation.yml) runs
in-tree gomutants against itself on every pull request and post-merge push to
`main`, gating both at `threshold-efficacy: "100"` and
`threshold-mcover: "100"`:

- **Pull requests**: `--changed-since origin/<base>` across `. ./internal/...`
  with `--test-flags=-short` so any surviving or uncovered mutant on changed
  lines fails the PR that introduces it.
- **Post-merge (`main`)**: full-tree run across `. ./internal/...` with
  `--test-flags=-short`, publishing the Stryker report to the
  [Stryker Dashboard](https://dashboard.stryker-mutator.io/reports/github.com/gomutants/gomutants/main).

Passing `--test-flags=-short` keeps the root package's mutation runs fast by
exercising its dedicated unit suites (`flags_test.go`, `main_unit_test.go`,
`pipeline_unit_test.go`) rather than the slow subprocess integration tests.

## Replicating Locally

```bash
# Full tree (matches CI)
gomutants --test-flags=-short --threshold-efficacy 100 --threshold-mcover 100 . ./internal/...

# Single package
gomutants --test-flags=-short ./internal/<pkg>/
```

## Keeping Survivors and Suppressions at Zero

Earlier self-mutation runs left surviving mutants and inline suppressions in a
handful of recurring patterns — unasserted file modes, unverified sort order,
dead/redundant defensive branches, and root-package code only exercised by slow
end-to-end tests. Closing those gaps without `// gomutants:disable*` relied on
three practices that apply to new changes as well:

1. **Test observable contracts directly**: assert file permission bits, output
   ordering, error-wrapping chains (`errors.Is`/`errors.As`), and boundary
   values in unit tests.
2. **Isolate CLI/pipeline logic behind fast seams**: keep external boundaries
   (clock, process exec, filesystem helpers, pipeline phases) swappable so the
   root package's `-short` unit tests stay fast and deterministic.
3. **Avoid equivalent-by-construction dead code**: prefer concise, idiomatic Go
   over redundant zero checks or unreachable guards that produce unkillable
   mutants.
