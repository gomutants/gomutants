#!/usr/bin/env bash
# Dev-loop benchmark harness: measures gomutants's incremental workflows
# (cold full run, warm cached rerun, --changed-since PR scope, and
# --run-mutant-id verification) on an in-repo package and a pinned real-world
# Go repository (spf13/cobra).
#
# Run from the repository root:
#   bash benchmarks/devloop.sh
#
# Options (via env vars):
#   WORKERS=10              Parallel workers (default: 10)
#   RUNS=3                  Hyperfine runs for fast scenarios (default: 3)
#   SKIP_EXTERNAL=1         Skip cloning/benchmarking spf13/cobra (offline mode)
#   COBRA_REF=v1.10.2       Git ref for spf13/cobra (default: v1.10.2)

set -euo pipefail

REPO_ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
cd "$REPO_ROOT"

GOMUTANTS="$REPO_ROOT/bin/gomutants"
OUT_DIR="$REPO_ROOT/benchmarks/out/devloop"
mkdir -p "$OUT_DIR"

WORKERS="${WORKERS:-10}"
RUNS="${RUNS:-3}"
SKIP_EXTERNAL="${SKIP_EXTERNAL:-0}"
COBRA_REF="${COBRA_REF:-v1.10.2}"

for binary in hyperfine jq go git; do
  command -v "$binary" >/dev/null || { echo "$binary required" >&2; exit 1; }
done

echo "Building gomutants..."
go build -o "$GOMUTANTS" .

cpu_info() {
  if [[ "$(uname)" == "Darwin" ]]; then
    sysctl -n machdep.cpu.brand_string 2>/dev/null || uname -m
  else
    grep -m1 "model name" /proc/cpuinfo | cut -d: -f2- | sed 's/^ *//'
  fi
}

WORK_DIR="$(mktemp -d "$OUT_DIR/work.XXXXXX")"
cleanup() {
  case "$WORK_DIR" in
    "$OUT_DIR"/work.*) rm -rf -- "$WORK_DIR" ;;
    *) ;;
  esac
}
trap cleanup EXIT

# Copy an isolated git repo snapshot so --changed-since works cleanly without
# touching the main working tree.
setup_inrepo_target() {
  local dir="$WORK_DIR/gomutants-mutator"
  mkdir -p "$dir/internal"
  cp "$REPO_ROOT/go.mod" "$REPO_ROOT/go.sum" "$dir/"
  cp -R "$REPO_ROOT/internal/mutator" "$dir/internal/mutator"
  cp -R "$REPO_ROOT/internal/patch" "$dir/internal/patch"
  (
    cd "$dir"
    git init -q
    git config user.email "bench@gomutants.local"
    git config user.name "bench"
    git config commit.gpgsign false
    git add -A
    git commit -q -m "baseline"
    go test ./internal/mutator/... >/dev/null
  ) >&2
  printf '%s\n' "$dir"
}

setup_cobra_target() {
  local cache_clone="$OUT_DIR/cobra-src"
  local dir="$WORK_DIR/cobra"
  if [[ ! -d "$cache_clone/.git" ]]; then
    echo "Cloning spf13/cobra ($COBRA_REF)..." >&2
    git clone --depth 1 --branch "$COBRA_REF" https://github.com/spf13/cobra.git "$cache_clone" >&2
  fi
  cp -R "$cache_clone" "$dir"
  (
    cd "$dir"
    git config user.email "bench@gomutants.local"
    git config user.name "bench"
    git config commit.gpgsign false
    go test . >/dev/null
  ) >&2
  printf '%s\n' "$dir"
}

# Measure the four dev-loop modes against a git-backed Go target:
#   1. cold full run (--cache=off, single timed run for large targets or hyperfine)
#   2. warm unchanged rerun (default cache + coverage memoization, hyperfine)
#   3. --changed-since HEAD (realistic 1-line edit in one function, hyperfine)
#   4. --run-mutant-id (single mutant verification, hyperfine)
bench_target() {
  local label="$1" dir="$2" pkg="$3" edit_file="$4" edit_search="$5" edit_replace="$6" cold_runs="$7"
  echo
  echo "===== Dev-loop target: $label ($pkg) ====="

  local cache_file="$OUT_DIR/${label}-cache.json"
  local cold_json="$OUT_DIR/${label}-cold.json"
  local warm_json="$OUT_DIR/${label}-warm.json"
  local pr_json="$OUT_DIR/${label}-pr.json"
  local single_json="$OUT_DIR/${label}-single.json"

  rm -f "$cache_file"

  echo "1/4 Cold full run (priming cache, $cold_runs run(s))..."
  (
    cd "$dir"
    hyperfine --warmup 0 --runs "$cold_runs" \
      --prepare "rm -f '$cache_file'" \
      --export-json "$OUT_DIR/${label}-cold-hf.json" \
      -n cold "\"$GOMUTANTS\" --workers $WORKERS --cache \"$cache_file\" --quiet --output \"$cold_json\" $pkg"
  )

  echo "2/4 Warm unchanged rerun ($RUNS runs)..."
  (
    cd "$dir"
    hyperfine --warmup 1 --runs "$RUNS" \
      --export-json "$OUT_DIR/${label}-warm-hf.json" \
      -n warm "\"$GOMUTANTS\" --workers $WORKERS --cache \"$cache_file\" --quiet --output \"$warm_json\" $pkg"
  )

  # Pick a real KILLED/LIVED mutant ID from the cold report for --run-mutant-id.
  local mutant_id
  mutant_id="$(jq -r '[.files[].mutations[] | select(.status=="KILLED" or .status=="LIVED")][0].id' "$cold_json")"
  [[ -n "$mutant_id" && "$mutant_id" != "null" ]] || { echo "No tested mutant found in $cold_json" >&2; exit 1; }
  echo "4-prep: Selected mutant ID: $mutant_id"

  echo "3/4 Single-mutant verification (--run-mutant-id, $RUNS runs)..."
  (
    cd "$dir"
    hyperfine --warmup 1 --runs "$RUNS" \
      --export-json "$OUT_DIR/${label}-single-hf.json" \
      -n single "\"$GOMUTANTS\" --workers $WORKERS --cache \"$cache_file\" --run-mutant-id \"$mutant_id\" --quiet --output \"$single_json\" $pkg"
  )

  echo "4/4 PR-scoped diff (--changed-since HEAD on 1-line edit in $edit_file, $RUNS runs)..."
  (
    cd "$dir"
    python3 -c '
import pathlib, sys
p = pathlib.Path(sys.argv[1])
src = p.read_text()
old, new = sys.argv[2], sys.argv[3]
assert old in src, f"pattern not found in {p}: {old!r}"
p.write_text(src.replace(old, new, 1))
' "$edit_file" "$edit_search" "$edit_replace"

    hyperfine --warmup 1 --runs "$RUNS" \
      --export-json "$OUT_DIR/${label}-pr-hf.json" \
      -n pr "\"$GOMUTANTS\" --workers $WORKERS --cache=off --changed-since HEAD --quiet --output \"$pr_json\" $pkg"

    git checkout -- "$edit_file"
  )
}

fmt_time() {
  local hf="$1"
  local mean std runs
  mean="$(jq -r '.results[0].mean' "$hf")"
  std="$(jq -r '.results[0].stddev' "$hf")"
  runs="$(jq -r '.results[0].times | length' "$hf")"
  if [[ "$runs" == "1" || "$std" == "null" ]]; then
    printf '%.2f s (1 run)' "$mean"
  else
    printf '%.2f ± %.2f s' "$mean" "$std"
  fi
}

ratio_vs_cold() {
  local cold_hf="$1" other_hf="$2"
  local cold other
  cold="$(jq -r '.results[0].mean' "$cold_hf")"
  other="$(jq -r '.results[0].mean' "$other_hf")"
  awk "BEGIN { printf \"%.1f×\", $cold / $other }"
}

mutant_total() {
  local report="$1"
  jq '[.files[].mutations[]] | length' "$report"
}

tested_count() {
  local report="$1"
  jq '[.files[].mutations[] | select(.status=="KILLED" or .status=="LIVED")] | length' "$report"
}

summarize_target() {
  local label="$1" title="$2" edit_desc="$3"
  local cold_hf="$OUT_DIR/${label}-cold-hf.json"
  local warm_hf="$OUT_DIR/${label}-warm-hf.json"
  local pr_hf="$OUT_DIR/${label}-pr-hf.json"
  local single_hf="$OUT_DIR/${label}-single-hf.json"
  local cold_json="$OUT_DIR/${label}-cold.json"
  local pr_json="$OUT_DIR/${label}-pr.json"

  cat <<EOF
### $title

| Mode | Wall time | Speedup vs cold | Mutants in scope |
|---|---:|---:|---:|
| Cold full run (default 28 mutators) | $(fmt_time "$cold_hf") | 1.0× | $(mutant_total "$cold_json") ($(tested_count "$cold_json") tested) |
| PR diff (\`--changed-since HEAD\`, $edit_desc) | **$(fmt_time "$pr_hf")** | **$(ratio_vs_cold "$cold_hf" "$pr_hf")** | $(mutant_total "$pr_json") ($(tested_count "$pr_json") tested) |
| Single-mutant verify (\`--run-mutant-id\`) | **$(fmt_time "$single_hf")** | **$(ratio_vs_cold "$cold_hf" "$single_hf")** | 1 |
| Warm cached rerun (unchanged tree) | **$(fmt_time "$warm_hf")** | **$(ratio_vs_cold "$cold_hf" "$warm_hf")** | $(mutant_total "$cold_json") (all cached) |

EOF
}

MUTATOR_DIR="$(setup_inrepo_target)"
bench_target \
  "mutator" \
  "$MUTATOR_DIR" \
  "./internal/mutator/..." \
  "internal/mutator/numeric_literal.go" \
  'if delta == 1 && v == math.MaxInt64 {' \
  'if delta > 0 && v == math.MaxInt64 {' \
  1

COBRA_RAN=0
if (( SKIP_EXTERNAL == 0 )); then
  COBRA_DIR="$(setup_cobra_target)"
  bench_target \
    "cobra" \
    "$COBRA_DIR" \
    "." \
    "command.go" \
    'if c.HasParent() {' \
    'if c != nil && c.HasParent() {' \
    1
  COBRA_RAN=1
fi

RESULTS_MD="$REPO_ROOT/benchmarks/devloop-results.md"
{
  echo "# Development-Loop Benchmark Results"
  echo
  echo "_Generated: $(date -u +'%Y-%m-%d')_"
  echo
  echo "| | |"
  echo "|---|---|"
  echo "| Host | $(uname -sm) |"
  echo "| CPU | $(cpu_info) |"
  echo "| Go | $(go version | awk '{print $3, $4}') |"
  echo "| gomutants | $("$GOMUTANTS" --version 2>&1 | head -1) |"
  echo "| workers | $WORKERS |"
  echo "| hyperfine runs (warm / PR / single) | $RUNS |"
  echo
  echo "Measures gomutants's full default 28-mutator catalog across the four inner-loop workflows using \`benchmarks/devloop.sh\`."
  echo
  summarize_target "mutator" "gomutants ./internal/mutator (in-repo)" "1-line edit in \`numeric_literal.go\`"
  if (( COBRA_RAN == 1 )); then
    summarize_target "cobra" "spf13/cobra $COBRA_REF (root package, ~6.1k LOC)" "1-line edit in \`command.go\`"
  fi
  cat <<'EOF'
## What this measures

- **Cold full run:** First-time mutation run with empty cache (`--cache` primed on this run).
- **PR diff (`--changed-since HEAD`):** Cold (`--cache=off`) run scoped to a 1-line edit in one function — what runs in CI on a PR or locally before a commit.
- **Single-mutant verify (`--run-mutant-id`):** Bypasses the cached verdict for one mutant, runs its covering tests, and writes the fresh verdict back to the cache.
- **Warm cached rerun:** Unchanged working tree with default cache enabled (including memoized coverage profile).
EOF
} >"$RESULTS_MD"

echo
echo "Wrote $RESULTS_MD"
