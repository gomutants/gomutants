#!/usr/bin/env bash
# Track C: Cross-tool developer-loop comparison (PR diff, warm cached reruns
# on unchanged tree and 1-file edit, and single-mutant verification).
#
# Run from the repository root:
#   bash benchmarks/devloop-compare.sh
#
# Selectors (env vars):
#   TOOLS=all                      Comma list or "all"
#   TARGETS=mutator,cobra          Targets to benchmark (default: mutator,cobra)
#   SKIP_EXTERNAL=0|1              Skip cobra (offline mode)
#   WORKERS=10                     Parallel worker count
#   RUNS=3                         Hyperfine runs for fast incremental modes
#   TIMEOUT_COEF=50                Shared timeout coefficient
#   MAX_RUN_SEC=900                Per-invocation cap in seconds

set -euo pipefail

BENCH_ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
REPO_ROOT="$(cd "$BENCH_ROOT/.." && pwd)"
cd "$REPO_ROOT"

# shellcheck source=adapters/common.sh
source "$BENCH_ROOT/adapters/common.sh"

ALL_TOOLS=(gomutants gremlins mutago gooze ooze go-mutesting gomu turango)
readonly MODE_PR_DIFF="pr-diff"
readonly MODE_CACHE_WARM="cache-warm"
readonly MODE_CACHE_EDIT1="cache-edit1"
readonly MODE_SINGLE="single"
TOOLS_FILTER="${TOOLS:-all}"
TARGETS_FILTER="${TARGETS:-mutator,cobra}"
SKIP_EXTERNAL="${SKIP_EXTERNAL:-0}"
WORKERS="${WORKERS:-10}"
RUNS="${RUNS:-3}"
TIMEOUT_COEF="${TIMEOUT_COEF:-15}"
MAX_RUN_SEC="${MAX_RUN_SEC:-900}"

DEV_OUT="$OUT_DIR/devloop-compare"
REPOS_DIR="$OUT_DIR/repos"
mkdir -p "$DEV_OUT"

for binary in hyperfine jq go git python3; do
  command -v "$binary" >/dev/null || { echo "$binary required" >&2; exit 1; }
done

if [[ ! -x "$REPO_ROOT/bin/gomutants" ]]; then
  echo "Building gomutants..."
  go build -o "$REPO_ROOT/bin/gomutants" .
fi

SELECTED_TOOLS=()
if [[ "$TOOLS_FILTER" == "all" ]]; then
  SELECTED_TOOLS=("${ALL_TOOLS[@]}")
else
  IFS=',' read -r -a SELECTED_TOOLS <<<"$TOOLS_FILTER"
fi

has_csv_item() {
  local csv="$1" needle="$2"
  [[ ",$csv," == *",$needle,"* ]]
}

WORK_ROOT="$(mktemp -d "$DEV_OUT/work.XXXXXX")"
BENCH_GOCACHE="$OUT_DIR/.gocache-devloop"
mkdir -p "$BENCH_GOCACHE"
export GOCACHE="$BENCH_GOCACHE"
cleanup() {
  case "$WORK_ROOT" in
    "$DEV_OUT"/work.*) rm -rf -- "$WORK_ROOT" ;;
    *) ;;
  esac
  rm -rf -- "$BENCH_GOCACHE"
}
trap cleanup EXIT

maybe_prune_gocache() {
  local kb
  kb="$(du -sk "$BENCH_GOCACHE" 2>/dev/null | awk '{print $1}')"
  if [[ -n "$kb" ]] && (( kb > 1572864 )); then
    rm -rf -- "$BENCH_GOCACHE"
    mkdir -p "$BENCH_GOCACHE"
  fi
}

prepare_devloop_repo() {
  local target="$1" dest="$2"
  rm -rf "$dest"
  mkdir -p "$dest"

  case "$target" in
    mutator)
      mkdir -p "$dest/internal"
      cp "$REPO_ROOT/go.mod" "$REPO_ROOT/go.sum" "$dest/"
      cp -R "$REPO_ROOT/internal/mutator" "$dest/internal/mutator"
      cp -R "$REPO_ROOT/internal/patch" "$dest/internal/patch"
      (
        cd "$dest"
        git init -q && git config user.email bench@local && git config user.name bench && git config commit.gpgsign false
        git add -A && git commit -q -m baseline
        go test ./internal/mutator >/dev/null
      )
      echo "./internal/mutator|internal/mutator/registry.go|include := len(only) > 0|include := len(only) >= 1"
      ;;
    cobra)
      local src="$REPOS_DIR/cobra"
      if [[ ! -d "$src/.git" ]]; then
        echo "MISSING|||"
        return 0
      fi
      cp -R "$src" "$dest/repo"
      mv "$dest/repo/"* "$dest/" 2>/dev/null || true
      mv "$dest/repo/".git "$dest/"
      rm -rf "$dest/repo"
      (
        cd "$dest"
        git config user.email bench@local && git config user.name bench && git config commit.gpgsign false
        go test . >/dev/null 2>&1
      )
      echo ".|command.go|if c.HasParent() {|if c != nil && c.HasParent() {"
      ;;
    *)
      echo "Unknown target: $target" >&2
      return 1
      ;;
  esac
}

apply_edit_and_commit() {
  local wdir="$1" edit_file="$2" old="$3" new="$4"
  python3 - "$wdir/$edit_file" "$old" "$new" <<'PY'
import pathlib, sys
p = pathlib.Path(sys.argv[1])
src = p.read_text()
old, new = sys.argv[2], sys.argv[3]
assert old in src, f"pattern not found in {p}: {old!r}"
p.write_text(src.replace(old, new, 1))
PY
  (
    cd "$wdir"
    git add "$edit_file"
    git commit -q -m "pr change"
  )
}

write_devloop_record() {
  local dest="$1" subtrack="$2" target="$3" tool="$4" ver="$5" eff_w="$6" status="$7" hf_json="$8" verdict_json="$9" note="${10:-}"
  python3 - "$dest" "$subtrack" "$target" "$tool" "$ver" "$eff_w" "$status" "$hf_json" "$verdict_json" "$note" <<'PY'
import json, pathlib, sys
dest, subtrack, target, tool, ver, eff_w, status, hf_p, v_p, note = sys.argv[1:11]
rec = {
    "track": "devloop",
    "scenario": f"{target}-{subtrack}",
    "subtrack": subtrack,
    "target": target,
    "mode": subtrack,
    "tool": tool,
    "version": ver,
    "requested_workers": int(eff_w),
    "effective_workers": int(eff_w),
    "status": status,
    "capped": (status == "capped"),
    "note": note or None,
    "wall_mean": None, "wall_stddev": None, "wall_median": None, "runs": 0,
    "verdict": None,
}
if status == "ok" and hf_p and pathlib.Path(hf_p).exists():
    hf = json.loads(pathlib.Path(hf_p).read_text())["results"][0]
    rec["wall_mean"] = hf["mean"]
    rec["wall_stddev"] = hf.get("stddev") or 0.0
    rec["wall_median"] = hf["median"]
    rec["runs"] = len(hf["times"])
    rec["times"] = hf["times"]
if v_p and pathlib.Path(v_p).exists():
    rec["verdict"] = json.loads(pathlib.Path(v_p).read_text())
pathlib.Path(dest).write_text(json.dumps(rec, indent=2) + "\n")
PY
}

bench_devloop_target() {
  local target="$1"
  echo
  echo "================ TRACK C: Dev-Loop ($target) ================"

  # --- C1: PR Diff (committed 1-line edit vs baseline commit) ---
  echo
  echo "--- C1: ${target}-pr-diff (1-line PR commit diff) ---"
  for tool in "${SELECTED_TOOLS[@]}"; do
    (
      # shellcheck source=/dev/null
      source "$BENCH_ROOT/adapters/${tool}.sh"
      adapter_available || exit 0
      if [[ "$target" == "cobra" && "$tool" == "gomu" && "${ALLOW_UNSAFE_GOMU_COBRA:-0}" != "1" ]]; then
        echo "  [$tool] skipped on cobra (known host OOM/crash on v0.3.0; set ALLOW_UNSAFE_GOMU_COBRA=1 to override)"
        write_devloop_record "$DEV_OUT/${target}__pr-diff__${tool}.record.json" "$MODE_PR_DIFF" "$target" "$tool" "$(adapter_version)" "$(adapter_effective_workers "$WORKERS")" "skipped" "" "" "skipped: host OOM/reboot under gomu v0.3.0 on cobra"
        exit 0
      fi
      if ! adapter_supports "diff"; then
        echo "  [$tool] skipped (no git-diff scoping)"
        exit 0
      fi

      local wdir="$WORK_ROOT/${target}-diff-${tool}"
      local spec pkg edit_file edit_old edit_new
      spec="$(prepare_devloop_repo "$target" "$wdir")"
      IFS='|' read -r pkg edit_file edit_old edit_new <<<"$spec"
      [[ "$pkg" == "MISSING" ]] && { echo "  [$tool] skipped (missing external repo)"; exit 0; }

      local base_sha
      base_sha="$(git -C "$wdir" rev-parse HEAD)"
      apply_edit_and_commit "$wdir" "$edit_file" "$edit_old" "$edit_new"

      local out_prefix="$DEV_OUT/${target}__pr-diff__${tool}"
      local verdict_json="${out_prefix}.verdict.json"
      local hf_json="${out_prefix}.hf.json"
      local record_json="${out_prefix}.record.json"
      local ver eff_w
      ver="$(adapter_version)"
      eff_w="$(adapter_effective_workers "$WORKERS")"

      local cmd
      cmd="$(adapter_cmd "$wdir" "$pkg" "diff" "$WORKERS" "$TIMEOUT_COEF" "$out_prefix" "base_ref=$base_sha")"
      printf "  %-14s (pr-diff, W=%s)... " "$tool" "$eff_w"

      local tool_tmp="${wdir}.tmp"
      mkdir -p "$tool_tmp"
      local rc=0
      (cd "$wdir" && TMPDIR="$tool_tmp" run_with_cap "$MAX_RUN_SEC" bash -c "$cmd") >"${out_prefix}.warmup.log" 2>&1 || rc=$?
      if (( rc == 124 )); then
        echo "CAPPED"
        write_devloop_record "$record_json" "$MODE_PR_DIFF" "$target" "$tool" "$ver" "$eff_w" "capped" "" "" "exceeded ${MAX_RUN_SEC}s"
        rm -rf "$wdir"
        exit 0
      elif (( rc != 0 )); then
        echo "FAILED (exit $rc; see ${out_prefix}.warmup.log)"
        write_devloop_record "$record_json" "$MODE_PR_DIFF" "$target" "$tool" "$ver" "$eff_w" "error" "" "" "exit $rc"
        rm -rf "$wdir"
        exit 0
      fi
      adapter_parse "$wdir" "$out_prefix" "$eff_w" "$verdict_json" 2>>"${out_prefix}.warmup.log" || true

      if (cd "$wdir" && TMPDIR="$tool_tmp" hyperfine --warmup 0 --runs "$RUNS" --export-json "$hf_json" -n "$tool" "$cmd") >"${out_prefix}.hf.log" 2>&1; then
        adapter_parse "$wdir" "$out_prefix" "$eff_w" "$verdict_json" 2>/dev/null || true
        write_devloop_record "$record_json" "$MODE_PR_DIFF" "$target" "$tool" "$ver" "$eff_w" "ok" "$hf_json" "$verdict_json"
        local m tst
        m="$(jq -r '.wall_mean | .*100 | round / 100' "$record_json")"
        tst="$(jq -r '(.verdict.killed // 0) + (.verdict.lived // 0)' "$record_json")"
        echo "OK (${m}s | tested=${tst})"
      else
        echo "HYPERFINE_FAILED"
        write_devloop_record "$record_json" "$MODE_PR_DIFF" "$target" "$tool" "$ver" "$eff_w" "error" "" "$verdict_json" "hyperfine failed"
      fi
      rm -rf "$wdir" "$tool_tmp"
      maybe_prune_gocache
    )
  done

  # --- C2 & C3: Warm Cache (unchanged tree + 1-file edit) ---
  echo
  echo "--- C2/C3: ${target}-cache (warm unchanged + 1-file edit) ---"
  for tool in "${SELECTED_TOOLS[@]}"; do
    (
      # shellcheck source=/dev/null
      source "$BENCH_ROOT/adapters/${tool}.sh"
      adapter_available || exit 0
      if [[ "$target" == "cobra" && "$tool" == "gomu" && "${ALLOW_UNSAFE_GOMU_COBRA:-0}" != "1" ]]; then
        echo "  [$tool] skipped on cobra (known host OOM/crash on v0.3.0)"
        write_devloop_record "$DEV_OUT/${target}__cache-warm__${tool}.record.json" "$MODE_CACHE_WARM" "$target" "$tool" "$(adapter_version)" "$(adapter_effective_workers "$WORKERS")" "skipped" "" "" "skipped: host OOM/reboot under gomu v0.3.0 on cobra"
        write_devloop_record "$DEV_OUT/${target}__cache-edit1__${tool}.record.json" "$MODE_CACHE_EDIT1" "$target" "$tool" "$(adapter_version)" "$(adapter_effective_workers "$WORKERS")" "skipped" "" "" "skipped: host OOM/reboot under gomu v0.3.0 on cobra"
        exit 0
      fi
      if ! adapter_supports "cache"; then
        echo "  [$tool] skipped (no persistent verdict cache)"
        exit 0
      fi

      local wdir="$WORK_ROOT/${target}-cache-${tool}"
      local spec pkg edit_file edit_old edit_new
      spec="$(prepare_devloop_repo "$target" "$wdir")"
      IFS='|' read -r pkg edit_file edit_old edit_new <<<"$spec"
      [[ "$pkg" == "MISSING" ]] && { echo "  [$tool] skipped (missing external repo)"; exit 0; }

      local cache_path="$DEV_OUT/${target}__cache-store__${tool}"
      rm -rf "$cache_path"
      local ver eff_w
      ver="$(adapter_version)"
      eff_w="$(adapter_effective_workers "$WORKERS")"

      local tool_tmp="${wdir}.tmp"
      mkdir -p "$tool_tmp"

      # Prime cache once
      local prime_prefix="$DEV_OUT/${target}__cache-prime__${tool}"
      local prime_cmd
      prime_cmd="$(adapter_cmd "$wdir" "$pkg" "cache-prime" "$WORKERS" "$TIMEOUT_COEF" "$prime_prefix" "cache_path=$cache_path")"
      printf "  %-14s (priming cache)... " "$tool"
      local rc=0
      (cd "$wdir" && TMPDIR="$tool_tmp" run_with_cap "$MAX_RUN_SEC" bash -c "$prime_cmd") >"${prime_prefix}.log" 2>&1 || rc=$?
      rm -rf "$tool_tmp" && mkdir -p "$tool_tmp"
      if (( rc == 124 )); then
        echo "CAPPED during prime"
        write_devloop_record "$DEV_OUT/${target}__cache-warm__${tool}.record.json" "$MODE_CACHE_WARM" "$target" "$tool" "$ver" "$eff_w" "capped" "" "" "prime capped"
        write_devloop_record "$DEV_OUT/${target}__cache-edit1__${tool}.record.json" "$MODE_CACHE_EDIT1" "$target" "$tool" "$ver" "$eff_w" "capped" "" "" "prime capped"
        rm -rf "$wdir"
        exit 0
      elif (( rc != 0 )); then
        echo "FAILED during prime (exit $rc)"
        write_devloop_record "$DEV_OUT/${target}__cache-warm__${tool}.record.json" "$MODE_CACHE_WARM" "$target" "$tool" "$ver" "$eff_w" "error" "" "" "prime exit $rc"
        rm -rf "$wdir"
        exit 0
      fi
      echo "primed"

      # C2: Warm unchanged rerun
      local warm_prefix="$DEV_OUT/${target}__cache-warm__${tool}"
      local warm_verdict="${warm_prefix}.verdict.json"
      local warm_hf="${warm_prefix}.hf.json"
      local warm_rec="${warm_prefix}.record.json"
      local warm_cmd
      warm_cmd="$(adapter_cmd "$wdir" "$pkg" "$MODE_CACHE_WARM" "$WORKERS" "$TIMEOUT_COEF" "$warm_prefix" "cache_path=$cache_path")"
      printf "  %-14s (C2 warm unchanged)... " "$tool"
      if (cd "$wdir" && TMPDIR="$tool_tmp" hyperfine --warmup 1 --runs "$RUNS" --export-json "$warm_hf" -n "$tool" "$warm_cmd") >"${warm_prefix}.hf.log" 2>&1; then
        GOOZE_REPORT_DIR="$cache_path" adapter_parse "$wdir" "$warm_prefix" "$eff_w" "$warm_verdict" 2>/dev/null || true
        write_devloop_record "$warm_rec" "$MODE_CACHE_WARM" "$target" "$tool" "$ver" "$eff_w" "ok" "$warm_hf" "$warm_verdict"
        local m
        m="$(jq -r '.wall_mean | .*100 | round / 100' "$warm_rec")"
        echo "OK (${m}s)"
      else
        echo "FAILED"
        write_devloop_record "$warm_rec" "$MODE_CACHE_WARM" "$target" "$tool" "$ver" "$eff_w" "error" "" "" "hyperfine failed"
      fi

      # C3: Warm rerun after 1-file edit in multi-file package (re-primed snapshot each run so edit invalidation is measured cleanly)
      local cache_snap="$DEV_OUT/${target}__cache-snap__${tool}"
      rm -rf "$cache_snap"
      if [[ -e "$cache_path" ]]; then
        cp -R "$cache_path" "$cache_snap"
      fi
      # Also snapshot gomu's local history file if present inside wdir
      local gomu_hist_snap="$DEV_OUT/${target}__gomu-hist__${tool}"
      rm -rf "$gomu_hist_snap"
      if [[ -f "$wdir/.gomu_history.json" ]]; then
        cp "$wdir/.gomu_history.json" "$gomu_hist_snap"
      fi

      apply_edit_and_commit "$wdir" "$edit_file" "$edit_old" "$edit_new"

      local edit_prefix="$DEV_OUT/${target}__cache-edit1__${tool}"
      local edit_verdict="${edit_prefix}.verdict.json"
      local edit_hf="${edit_prefix}.hf.json"
      local edit_rec="${edit_prefix}.record.json"
      local edit_cmd
      edit_cmd="$(adapter_cmd "$wdir" "$pkg" "$MODE_CACHE_WARM" "$WORKERS" "$TIMEOUT_COEF" "$edit_prefix" "cache_path=$cache_path")"
      local prep_cmd="true"
      if [[ -e "$cache_snap" ]]; then
        prep_cmd="rm -rf '$cache_path' && cp -R '$cache_snap' '$cache_path'"
      elif [[ -f "$gomu_hist_snap" ]]; then
        prep_cmd="cp '$gomu_hist_snap' '$wdir/.gomu_history.json'"
      fi

      printf "  %-14s (C3 warm 1-file edit)... " "$tool"
      local e_rc=0 t0_e t1_e e_sec
      rm -rf "$tool_tmp" && mkdir -p "$tool_tmp"
      t0_e="$(python3 -c 'import time; print(time.time())')"
      (cd "$wdir" && TMPDIR="$tool_tmp" bash -c "$prep_cmd" && TMPDIR="$tool_tmp" run_with_cap "$MAX_RUN_SEC" bash -c "$edit_cmd") >"${edit_prefix}.warmup.log" 2>&1 || e_rc=$?
      t1_e="$(python3 -c 'import time; print(time.time())')"
      e_sec="$(python3 -c "print(round($t1_e - $t0_e, 3))")"
      rm -rf "$tool_tmp" && mkdir -p "$tool_tmp"
      local c3_runs="$RUNS"
      if python3 -c "import sys; sys.exit(0 if float('$e_sec') > 30 and int('$RUNS') > 1 else 1)"; then
        c3_runs=1
      fi
      if (( e_rc == 124 )); then
        echo "CAPPED"
        write_devloop_record "$edit_rec" "$MODE_CACHE_EDIT1" "$target" "$tool" "$ver" "$eff_w" "capped" "" "" "exceeded ${MAX_RUN_SEC}s"
      elif (( e_rc == 0 )) && python3 -c "import sys; sys.exit(0 if float('$e_sec') > 90 else 1)"; then
        GOOZE_REPORT_DIR="$cache_path" adapter_parse "$wdir" "$edit_prefix" "$eff_w" "$edit_verdict" 2>/dev/null || true
        python3 - "$edit_rec" "$MODE_CACHE_EDIT1" "$target" "$tool" "$ver" "$eff_w" "$e_sec" "$edit_verdict" <<'PY'
import json, pathlib, sys
dest, subtrack, target, tool, ver, eff_w, sec, v_p = sys.argv[1:9]
rec = {
    "track": "devloop", "scenario": f"{target}-{subtrack}", "subtrack": subtrack,
    "target": target, "mode": subtrack, "tool": tool, "version": ver,
    "requested_workers": int(eff_w), "effective_workers": int(eff_w),
    "status": "ok", "capped": False, "note": None,
    "wall_mean": float(sec), "wall_stddev": 0.0, "wall_median": float(sec), "runs": 1, "times": [float(sec)],
    "verdict": json.loads(pathlib.Path(v_p).read_text()) if pathlib.Path(v_p).exists() else None,
}
pathlib.Path(dest).write_text(json.dumps(rec, indent=2) + "\n")
PY
        echo "OK (${e_sec}s [1 run])"
      elif (( e_rc == 0 )) && (cd "$wdir" && TMPDIR="$tool_tmp" hyperfine --warmup 0 --runs "$c3_runs" --prepare "$prep_cmd" --export-json "$edit_hf" -n "$tool" "$edit_cmd") >"${edit_prefix}.hf.log" 2>&1; then
        GOOZE_REPORT_DIR="$cache_path" adapter_parse "$wdir" "$edit_prefix" "$eff_w" "$edit_verdict" 2>/dev/null || true
        write_devloop_record "$edit_rec" "$MODE_CACHE_EDIT1" "$target" "$tool" "$ver" "$eff_w" "ok" "$edit_hf" "$edit_verdict"
        local m
        m="$(jq -r '.wall_mean | .*100 | round / 100' "$edit_rec")"
        echo "OK (${m}s)"
      else
        echo "FAILED (exit $e_rc)"
        write_devloop_record "$edit_rec" "$MODE_CACHE_EDIT1" "$target" "$tool" "$ver" "$eff_w" "error" "" "" "exit $e_rc"
      fi

      rm -rf "$wdir" "$tool_tmp" "$cache_snap" "$gomu_hist_snap"
      maybe_prune_gocache
    )
  done

  # --- C4: Single-Mutant Verification ---
  echo
  echo "--- C4: ${target}-single-mutant (targeted verification of 1 mutant ID) ---"
  for tool in "${SELECTED_TOOLS[@]}"; do
    (
      # shellcheck source=/dev/null
      source "$BENCH_ROOT/adapters/${tool}.sh"
      adapter_available || exit 0
      if ! adapter_supports "single-mutant"; then
        echo "  [$tool] skipped (no single-mutant rerun flag)"
        exit 0
      fi

      local wdir="$WORK_ROOT/${target}-single-${tool}"
      local spec pkg edit_file edit_old edit_new
      spec="$(prepare_devloop_repo "$target" "$wdir")"
      IFS='|' read -r pkg edit_file edit_old edit_new <<<"$spec"
      [[ "$pkg" == "MISSING" ]] && { echo "  [$tool] skipped (missing external repo)"; exit 0; }

      local ver eff_w
      ver="$(adapter_version)"
      eff_w="$(adapter_effective_workers "$WORKERS")"
      local cache_path="$DEV_OUT/${target}__single-cache__${tool}"
      rm -rf "$cache_path"

      # Discover a valid mutant ID (use dry-run / matched-core / primed run).
      local disc_prefix="$DEV_OUT/${target}__single-disc__${tool}"
      local mutant_id=""
      case "$tool" in
        gomutants)
          # Prime cache on matched4 (fast) or reuse cache-store if present, then grab first KILLED ID
          local src_cache="$DEV_OUT/${target}__cache-store__gomutants"
          if [[ -f "$src_cache" ]]; then
            cp "$src_cache" "$cache_path"
            (cd "$wdir" && "$(adapter_bin)" --workers "$WORKERS" --cache "$cache_path" --quiet --output "${disc_prefix}.json" "$pkg" </dev/null >/dev/null 2>&1) || true
          else
            (cd "$wdir" && "$(adapter_bin)" --workers "$WORKERS" --only ARITHMETIC_BASE --cache "$cache_path" --quiet --output "${disc_prefix}.json" "$pkg" </dev/null >/dev/null 2>&1) || true
          fi
          mutant_id="$(adapter_first_mutant_id "$disc_prefix")"
          ;;
        gremlins)
          (cd "$wdir" && "$(adapter_bin)" unleash --silent --test-selection --map-workers "$WORKERS" --workers "$WORKERS" --increment-decrement=false --invert-negatives=false --conditionals-boundary=false --conditionals-negation=false --output "${disc_prefix}.json" "$pkg" </dev/null >/dev/null 2>&1) || true
          mutant_id="$(adapter_first_mutant_id "$disc_prefix")"
          ;;
        mutago)
          # Mutago --run-mutant-id takes IDs from mutago-agentic.json (escaped mutants). Run narrow mutator to get one.
          local dis
          dis="$(_mutago_disable_except "arithmetic/base expression/comparison")"
          (cd "$wdir" && eval "\"$(adapter_bin)\" --coverage --per-test --workers=$WORKERS --quiet --no-diffs --logger-agentic-json $dis $pkg </dev/null >/dev/null 2>&1") || true
          mutant_id="$(adapter_first_mutant_id "$wdir")"
          if [[ -z "$mutant_id" ]]; then
            # Fallback: full default catalog dry/agentic on small slice to find an escaped mutant ID
            (cd "$wdir" && "$(adapter_bin)" --coverage --per-test --workers="$WORKERS" --quiet --no-diffs --logger-agentic-json "$pkg" </dev/null >/dev/null 2>&1) || true
            mutant_id="$(adapter_first_mutant_id "$wdir")"
          fi
          ;;
        turango)
          mkdir -p "$cache_path"
          (cd "$wdir" && "$(adapter_bin)" test -mutate=. -mutatescope=impact -mutateparallel="$WORKERS" -mutateoperators=operator/boundary -mutatecache="$cache_path" -mutateoutput="${disc_prefix}-turango" "$pkg" </dev/null >/dev/null 2>&1) || true
          mutant_id="$(adapter_first_mutant_id "$disc_prefix")"
          ;;
        *) ;;
      esac

      local single_prefix="$DEV_OUT/${target}__single__${tool}"
      local single_verdict="${single_prefix}.verdict.json"
      local single_hf="${single_prefix}.hf.json"
      local single_rec="${single_prefix}.record.json"

      if [[ -z "$mutant_id" ]]; then
        echo "  [$tool] skipped (no mutant ID available for --run-mutant-id)"
        write_devloop_record "$single_rec" "$MODE_SINGLE" "$target" "$tool" "$ver" "$eff_w" "skipped" "" "" "no mutant id emitted (e.g. 0 escaped for agentic-only IDs)"
        rm -rf "$wdir"
        exit 0
      fi

      local single_cmd
      single_cmd="$(adapter_cmd "$wdir" "$pkg" "$MODE_SINGLE" "$WORKERS" "$TIMEOUT_COEF" "$single_prefix" "cache_path=$cache_path" "mutant_id=$mutant_id")"
      printf "  %-14s (C4 single id=%s)... " "$tool" "${mutant_id:0:24}"

      local tool_tmp="${wdir}.tmp"
      mkdir -p "$tool_tmp"
      local s_rc=0
      (cd "$wdir" && TMPDIR="$tool_tmp" run_with_cap "$MAX_RUN_SEC" bash -c "$single_cmd") >"${single_prefix}.warmup.log" 2>&1 || s_rc=$?
      rm -rf "$tool_tmp" && mkdir -p "$tool_tmp"
      if (( s_rc != 0 )); then
        echo "FAILED (exit $s_rc; see ${single_prefix}.warmup.log)"
        write_devloop_record "$single_rec" "$MODE_SINGLE" "$target" "$tool" "$ver" "$eff_w" "error" "" "" "exit $s_rc"
        rm -rf "$wdir"
        exit 0
      fi

      if (cd "$wdir" && TMPDIR="$tool_tmp" hyperfine --warmup 0 --runs "$RUNS" --export-json "$single_hf" -n "$tool" "$single_cmd") >"${single_prefix}.hf.log" 2>&1; then
        adapter_parse "$wdir" "$single_prefix" "$eff_w" "$single_verdict" 2>/dev/null || true
        write_devloop_record "$single_rec" "$MODE_SINGLE" "$target" "$tool" "$ver" "$eff_w" "ok" "$single_hf" "$single_verdict" "id=$mutant_id"
        local m
        m="$(jq -r '.wall_mean | .*100 | round / 100' "$single_rec")"
        echo "OK (${m}s)"
      else
        echo "HYPERFINE_FAILED"
        write_devloop_record "$single_rec" "$MODE_SINGLE" "$target" "$tool" "$ver" "$eff_w" "error" "" "" "hyperfine failed"
      fi
      rm -rf "$wdir" "$tool_tmp"
      maybe_prune_gocache
    )
  done
}

for t in mutator cobra; do
  if ! has_csv_item "$TARGETS_FILTER" "$t"; then
    continue
  fi
  if (( SKIP_EXTERNAL == 1 )) && [[ "$t" == "cobra" ]]; then
    continue
  fi
  bench_devloop_target "$t"
done

echo
echo "Rendering updated benchmark summary..."
python3 "$BENCH_ROOT/summarize.py" --out-dir "$OUT_DIR" --results-md "$BENCH_ROOT/results.md"
