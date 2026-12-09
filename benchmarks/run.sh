#!/usr/bin/env bash
# Multi-track benchmark harness: compares gomutants against all 7 active Go
# mutation-testing competitors (Gremlins, Mutago, Gooze, Ooze, go-mutesting,
# gomu, turango) across cold matched, cold default, scaling, and resource tracks.
#
# Run from the repository root:
#   bash benchmarks/run.sh
#
# Selectors (env vars):
#   TOOLS=all                      Comma list or "all" (default: all 8)
#   TRACKS=cold-matched,cold-defaults,scaling,resources
#   TARGETS=small,mutator,uuid,cobra,multipkg
#   SKIP_EXTERNAL=0|1              Skip uuid & cobra (offline mode)
#   WORKERS=10                     Parallel worker count
#   RUNS=3                         Hyperfine runs for fast/medium scenarios
#   LARGE_RUNS=1                   Hyperfine runs for large targets (cobra, multipkg)
#   TIMEOUT_COEF=50                Shared timeout coefficient ceiling
#   MAX_RUN_SEC=900                Per-invocation cap in seconds (15 min default)
#
# Flags:
#   --summarize-only               Re-render results.md/json/csv from saved JSON

set -euo pipefail

BENCH_ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
REPO_ROOT="$(cd "$BENCH_ROOT/.." && pwd)"
cd "$REPO_ROOT"

# shellcheck source=adapters/common.sh
source "$BENCH_ROOT/adapters/common.sh"

SUMMARIZE_ONLY=0
if [[ "${1:-}" == "--summarize-only" ]]; then
  SUMMARIZE_ONLY=1
fi

ALL_TOOLS=(gomutants gremlins mutago gooze ooze go-mutesting gomu turango)
readonly MODE_DEFAULTS="defaults"
TOOLS_FILTER="${TOOLS:-all}"
TRACKS_FILTER="${TRACKS:-cold-matched,cold-defaults,scaling,resources}"
TARGETS_FILTER="${TARGETS:-small,mutator,uuid,cobra,multipkg}"
SKIP_EXTERNAL="${SKIP_EXTERNAL:-0}"
WORKERS="${WORKERS:-10}"
RUNS="${RUNS:-3}"
LARGE_RUNS="${LARGE_RUNS:-1}"
TIMEOUT_COEF="${TIMEOUT_COEF:-15}"
MAX_RUN_SEC="${MAX_RUN_SEC:-900}"

RUNS_DIR="$OUT_DIR/runs"
REPOS_DIR="$OUT_DIR/repos"
mkdir -p "$RUNS_DIR"

for binary in hyperfine jq go git python3; do
  command -v "$binary" >/dev/null || { echo "$binary required" >&2; exit 1; }
done

if (( SUMMARIZE_ONLY == 1 )); then
  python3 "$BENCH_ROOT/summarize.py" --out-dir "$OUT_DIR" --results-md "$BENCH_ROOT/results.md"
  exit 0
fi

echo "Building gomutants..."
go build -o "$REPO_ROOT/bin/gomutants" .

# Resolve selected tools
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

WORK_ROOT="$(mktemp -d "$OUT_DIR/run-work.XXXXXX")"
BENCH_GOCACHE="$OUT_DIR/.gocache"
mkdir -p "$BENCH_GOCACHE"
export GOCACHE="$BENCH_GOCACHE"
cleanup() {
  case "$WORK_ROOT" in
    "$OUT_DIR"/run-work.*) rm -rf -- "$WORK_ROOT" ;;
    *) ;;
  esac
  rm -rf -- "$BENCH_GOCACHE"
}
trap cleanup EXIT

prune_gocache() {
  rm -rf -- "$BENCH_GOCACHE"
  mkdir -p "$BENCH_GOCACHE"
}

maybe_prune_gocache() {
  local kb
  kb="$(du -sk "$BENCH_GOCACHE" 2>/dev/null | awk '{print $1}')"
  if [[ -n "$kb" ]] && (( kb > 1572864 )); then
    prune_gocache
  fi
}

# Prepare an isolated git-backed copy of a target fixture in $dest and echo
# the Go package pattern to test inside $dest.
prepare_target_fixture() {
  local target="$1" dest="$2"
  rm -rf "$dest"
  mkdir -p "$dest"

  case "$target" in
    small)
      mkdir -p "$dest/simple"
      cp "$REPO_ROOT"/testdata/simple/*.go "$dest/simple/"
      (
        cd "$dest"
        go mod init example.com/bench >/dev/null 2>&1
        git init -q && git config user.email bench@local && git config user.name bench && git config commit.gpgsign false
        git add -A && git commit -q -m baseline
        go test ./simple >/dev/null 2>&1
      )
      echo "./simple"
      ;;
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
      echo "./internal/mutator"
      ;;
    multipkg)
      mkdir -p "$dest/internal"
      cp "$REPO_ROOT/go.mod" "$REPO_ROOT/go.sum" "$dest/"
      for p in gotest proctree patch mutator; do
        cp -R "$REPO_ROOT/internal/$p" "$dest/internal/$p"
      done
      (
        cd "$dest"
        git init -q && git config user.email bench@local && git config user.name bench && git config commit.gpgsign false
        git add -A && git commit -q -m baseline
        go test ./internal/... >/dev/null 2>&1
      )
      echo "./internal/..."
      ;;
    uuid)
      local src="$REPOS_DIR/uuid"
      if [[ ! -d "$src/.git" ]]; then
        echo "MISSING"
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
      echo "."
      ;;
    cobra)
      local src="$REPOS_DIR/cobra"
      if [[ ! -d "$src/.git" ]]; then
        echo "MISSING"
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
      echo "."
      ;;
    *)
      echo "Unknown target: $target" >&2
      return 1
      ;;
  esac
}

# Measure one (track, scenario, target, mode, tool, workers, runs, extra_kv...)
measure_one() {
  local track="$1" scenario="$2" target="$3" mode="$4" tool="$5" workers="$6" runs="$7"
  shift 7 || true
  local extra_kvs=("$@")

  (
    # shellcheck source=/dev/null
    source "$BENCH_ROOT/adapters/${tool}.sh"

    if ! adapter_available; then
      echo "  [$tool] skipped (not installed)"
      exit 0
    fi

    if [[ "$mode" != "$MODE_DEFAULTS" ]] && ! adapter_supports "$mode"; then
      echo "  [$tool] skipped (mode '$mode' unsupported)"
      exit 0
    fi
    if [[ "$target" == "multipkg" ]] && ! adapter_supports "multipkg"; then
      echo "  [$tool] skipped (multi-package unsupported)"
      exit 0
    fi

    local eff_w
    eff_w="$(adapter_effective_workers "$workers")"
    # In scaling track, skip W>1 for sequential tools (W=1 already captured).
    if [[ "$track" == "scaling" ]] && (( workers > 1 )) && (( eff_w == 1 )); then
      echo "  [$tool] skipped at W=$workers (sequential; effective_workers=1)"
      exit 0
    fi

    local slug="${track}__${scenario}__${tool}"
    local wdir="$WORK_ROOT/${slug}"
    local pkg
    pkg="$(prepare_target_fixture "$target" "$wdir")"
    if [[ "$pkg" == "MISSING" ]]; then
      echo "  [$tool] skipped (external repo '$target' not cloned; run install-tools.sh)"
      exit 0
    fi

    adapter_prepare "$wdir" "$pkg" "$mode"
    (cd "$wdir" && git add -A && (git diff --cached --quiet || git commit -q -m "adapter prep"))

    local out_prefix="$RUNS_DIR/${slug}"
    local verdict_json="${out_prefix}.verdict.json"
    local hf_json="${out_prefix}.hf.json"
    local record_json="${out_prefix}.record.json"
    local ver
    ver="$(adapter_version)"

    local cmd
    if (( ${#extra_kvs[@]} > 0 )); then
      cmd="$(adapter_cmd "$wdir" "$pkg" "$mode" "$workers" "$TIMEOUT_COEF" "$out_prefix" "${extra_kvs[@]}")"
    else
      cmd="$(adapter_cmd "$wdir" "$pkg" "$mode" "$workers" "$TIMEOUT_COEF" "$out_prefix")"
    fi

    printf "  %-14s (%s, W=%s, runs=%s)... " "$tool" "$scenario" "$eff_w" "$runs"

    local tool_tmp="$WORK_ROOT/.tmp-${slug}"
    mkdir -p "$tool_tmp"

    # 1. Warmup + verdict validation with MAX_RUN_SEC cap.
    local warm_rc=0
    local t0 t1 warm_sec
    t0="$(python3 -c 'import time; print(time.time())')"
    (cd "$wdir" && TMPDIR="$tool_tmp" run_with_cap "$MAX_RUN_SEC" bash -c "$cmd") >"${out_prefix}.warmup.log" 2>&1 || warm_rc=$?
    t1="$(python3 -c 'import time; print(time.time())')"
    warm_sec="$(python3 -c "print(round($t1 - $t0, 3))")"
    rm -rf "$tool_tmp" && mkdir -p "$tool_tmp"

    if (( warm_rc == 124 )); then
      echo "CAPPED (>${MAX_RUN_SEC}s)"
      python3 - "$record_json" "$track" "$scenario" "$target" "$mode" "$tool" "$ver" "$workers" "$eff_w" "$MAX_RUN_SEC" <<'PY'
import json, pathlib, sys
dest, track, scenario, target, mode, tool, ver, req_w, eff_w, cap = sys.argv[1:11]
rec = {
    "track": track, "scenario": scenario, "target": target, "mode": mode,
    "tool": tool, "version": ver, "requested_workers": int(req_w), "effective_workers": int(eff_w),
    "status": "capped", "capped": True, "cap_seconds": int(cap),
    "wall_mean": float(cap), "wall_stddev": 0.0, "wall_median": float(cap), "runs": 0,
    "verdict": {"tool": tool, "version": ver, "effective_workers": int(eff_w), "total": 0, "killed": 0, "lived": 0, "not_covered": 0, "not_viable": 0, "timed_out": 0, "error": 0, "skipped": 0, "capped": True},
}
pathlib.Path(dest).write_text(json.dumps(rec, indent=2) + "\n")
PY
      rm -rf "$wdir" "$tool_tmp"
      exit 0
    elif (( warm_rc != 0 )); then
      echo "FAILED (exit $warm_rc; see ${out_prefix}.warmup.log)"
      python3 - "$record_json" "$track" "$scenario" "$target" "$mode" "$tool" "$ver" "$workers" "$eff_w" "$warm_rc" <<'PY'
import json, pathlib, sys
dest, track, scenario, target, mode, tool, ver, req_w, eff_w, rc = sys.argv[1:11]
rec = {
    "track": track, "scenario": scenario, "target": target, "mode": mode,
    "tool": tool, "version": ver, "requested_workers": int(req_w), "effective_workers": int(eff_w),
    "status": "error", "error_exit": int(rc), "capped": False,
    "wall_mean": None, "wall_stddev": None, "wall_median": None, "runs": 0, "verdict": None,
}
pathlib.Path(dest).write_text(json.dumps(rec, indent=2) + "\n")
PY
      rm -rf "$wdir" "$tool_tmp"
      exit 0
    fi

    # Parse verdict from warmup (always fresh).
    if ! adapter_parse "$wdir" "$out_prefix" "$eff_w" "$verdict_json" 2>>"${out_prefix}.warmup.log"; then
      echo "PARSE_FAILED"
      rm -rf "$wdir" "$tool_tmp"
      exit 0
    fi

    # Verify working tree cleanliness.
    local dirty
    dirty="$(git -C "$wdir" diff --name-only || true)"
    local clean_tree="true"
    [[ -n "$dirty" ]] && clean_tree="false"

    # 2. If runs == 1 and the first pass already took > 90s (GOCACHE was warmed
    # by prepare_target_fixture's baseline `go test`), record it directly instead
    # of repeating a multi-minute scan twice.
    if [[ "$track" != "resources" ]] && (( runs == 1 )) && python3 -c "import sys; sys.exit(0 if float('$warm_sec') > 90 else 1)"; then
      python3 - "$record_json" "$track" "$scenario" "$target" "$mode" "$tool" "$ver" "$workers" "$eff_w" "$warm_sec" "$verdict_json" "$clean_tree" <<'PY'
import json, pathlib, sys
dest, track, scenario, target, mode, tool, ver, req_w, eff_w, sec, vpath, clean = sys.argv[1:13]
verdict = json.loads(pathlib.Path(vpath).read_text())
rec = {
    "track": track, "scenario": scenario, "target": target, "mode": mode,
    "tool": tool, "version": ver, "requested_workers": int(req_w), "effective_workers": int(eff_w),
    "status": "ok", "capped": False, "clean_tree": (clean == "true"),
    "wall_mean": float(sec), "wall_stddev": 0.0,
    "wall_median": float(sec), "wall_min": float(sec), "wall_max": float(sec),
    "runs": 1, "times": [float(sec)],
    "verdict": verdict,
}
pathlib.Path(dest).write_text(json.dumps(rec, indent=2) + "\n")
PY
      local mean_disp tot_disp tested_disp
      mean_disp="$(jq -r '.wall_mean | .*100 | round / 100' "$record_json")"
      tot_disp="$(jq -r '.verdict.total' "$record_json")"
      tested_disp="$(jq -r '.verdict.killed + .verdict.lived' "$record_json")"
      echo "OK (${mean_disp}s [1 run] | total=${tot_disp}, tested=${tested_disp})"
      rm -rf "$wdir" "$tool_tmp"
      exit 0
    fi

    # Otherwise, if warmup took > 90s on a multi-run track, drop to 1 timed run.
    local eff_runs="$runs"
    if python3 -c "import sys; sys.exit(0 if float('$warm_sec') > 90 and int('$runs') > 1 else 1)"; then
      eff_runs=1
    fi

    if [[ "$track" == "resources" ]]; then
      # Track E: capture peak RSS & user/sys CPU via /usr/bin/time.
      local time_log="${out_prefix}.time.log"
      local time_flag="-l"
      [[ "$(uname)" != "Darwin" ]] && time_flag="-v"
      local t_rc=0
      (cd "$wdir" && TMPDIR="$tool_tmp" /usr/bin/time "$time_flag" bash -c "$cmd") >"${out_prefix}.res.out" 2>"$time_log" || t_rc=$?
      rm -rf "$tool_tmp" && mkdir -p "$tool_tmp"
      adapter_parse "$wdir" "$out_prefix" "$eff_w" "$verdict_json" 2>/dev/null || true
      python3 - "$record_json" "$track" "$scenario" "$target" "$mode" "$tool" "$ver" "$workers" "$eff_w" "$verdict_json" "$time_log" "$clean_tree" <<'PY'
import json, pathlib, platform, re, sys
dest, track, scenario, target, mode, tool, ver, req_w, eff_w, vpath, tlog, clean = sys.argv[1:13]
txt = pathlib.Path(tlog).read_text(errors="replace")
wall = user = sys_t = rss_mib = None
if platform.system() == "Darwin":
    m = re.search(r"([\d.]+)\s+real\s+([\d.]+)\s+user\s+([\d.]+)\s+sys", txt)
    if m:
        wall, user, sys_t = float(m.group(1)), float(m.group(2)), float(m.group(3))
    m_rss = re.search(r"(\d+)\s+maximum resident set size", txt)
    if m_rss:
        # macOS reports bytes
        rss_mib = round(int(m_rss.group(1)) / (1024 * 1024), 1)
    m_pf = re.search(r"(\d+)\s+peak memory footprint", txt)
    peak_mib = round(int(m_pf.group(1)) / (1024 * 1024), 1) if m_pf else rss_mib
else:
    m_u = re.search(r"User time \(seconds\):\s*([\d.]+)", txt)
    m_s = re.search(r"System time \(seconds\):\s*([\d.]+)", txt)
    m_r = re.search(r"Maximum resident set size \(kbytes\):\s*(\d+)", txt)
    user = float(m_u.group(1)) if m_u else None
    sys_t = float(m_s.group(1)) if m_s else None
    rss_mib = round(int(m_r.group(1)) / 1024, 1) if m_r else None
    peak_mib = rss_mib
verdict = json.loads(pathlib.Path(vpath).read_text())
rec = {
    "track": track, "scenario": scenario, "target": target, "mode": mode,
    "tool": tool, "version": ver, "requested_workers": int(req_w), "effective_workers": int(eff_w),
    "status": "ok", "capped": False, "clean_tree": (clean == "true"),
    "wall_mean": wall, "wall_stddev": 0.0, "wall_median": wall, "runs": 1,
    "user_sec": user, "sys_sec": sys_t, "peak_rss_mib": rss_mib, "peak_footprint_mib": peak_mib,
    "verdict": verdict,
}
pathlib.Path(dest).write_text(json.dumps(rec, indent=2) + "\n")
PY
      local rss_disp wall_disp
      rss_disp="$(jq -r '.peak_rss_mib // "n/a"' "$record_json")"
      wall_disp="$(jq -r '.wall_mean // "n/a"' "$record_json")"
      echo "OK (wall=${wall_disp}s, peak_rss=${rss_disp} MiB)"
    else
      # Hyperfine timing (warmup already done above).
      local hf_rc=0
      (cd "$wdir" && TMPDIR="$tool_tmp" hyperfine --warmup 0 --runs "$eff_runs" --prepare "rm -rf '$tool_tmp' && mkdir -p '$tool_tmp'" --export-json "$hf_json" -n "$tool" "$cmd") >"${out_prefix}.hf.log" 2>&1 || hf_rc=$?
      if (( hf_rc != 0 )); then
        echo "HYPERFINE_FAILED (exit $hf_rc)"
        rm -rf "$wdir" "$tool_tmp"
        exit 0
      fi
      # Re-parse latest verdict from final hyperfine run.
      adapter_parse "$wdir" "$out_prefix" "$eff_w" "$verdict_json" 2>/dev/null || true

      python3 - "$record_json" "$track" "$scenario" "$target" "$mode" "$tool" "$ver" "$workers" "$eff_w" "$hf_json" "$verdict_json" "$clean_tree" <<'PY'
import json, pathlib, sys
dest, track, scenario, target, mode, tool, ver, req_w, eff_w, hfpath, vpath, clean = sys.argv[1:13]
hf = json.loads(pathlib.Path(hfpath).read_text())["results"][0]
verdict = json.loads(pathlib.Path(vpath).read_text())
rec = {
    "track": track, "scenario": scenario, "target": target, "mode": mode,
    "tool": tool, "version": ver, "requested_workers": int(req_w), "effective_workers": int(eff_w),
    "status": "ok", "capped": False, "clean_tree": (clean == "true"),
    "wall_mean": hf["mean"], "wall_stddev": hf.get("stddev") or 0.0,
    "wall_median": hf["median"], "wall_min": hf["min"], "wall_max": hf["max"],
    "runs": len(hf["times"]), "times": hf["times"],
    "verdict": verdict,
}
pathlib.Path(dest).write_text(json.dumps(rec, indent=2) + "\n")
PY
      local mean_disp tot_disp tested_disp
      mean_disp="$(jq -r '.wall_mean | .*100 | round / 100' "$record_json")"
      tot_disp="$(jq -r '.verdict.total' "$record_json")"
      tested_disp="$(jq -r '.verdict.killed + .verdict.lived' "$record_json")"
      echo "OK (${mean_disp}s | total=${tot_disp}, tested=${tested_disp})"
    fi

    rm -rf "$wdir" "$tool_tmp"
    maybe_prune_gocache
  )
}

target_enabled() {
  local t="$1"
  if ! has_csv_item "$TARGETS_FILTER" "$t"; then
    return 1
  fi
  if (( SKIP_EXTERNAL == 1 )) && [[ "$t" == "uuid" || "$t" == "cobra" ]]; then
    return 1
  fi
  return 0
}

# =============================================================================
# Track A: Cold Matched Operators (Pure Engine Speed)
# =============================================================================
if has_csv_item "$TRACKS_FILTER" "cold-matched"; then
  echo
  echo "================ TRACK A: Cold Matched Operators ================"

  # A1: Tight 4-op set (gomutants, gremlins, mutago)
  for t in small mutator uuid; do
    target_enabled "$t" || continue
    echo
    echo "--- A1: ${t}-matched4 (4 shared operators: arithmetic, boundary, negation, invert-negatives) ---"
    for tool in "${SELECTED_TOOLS[@]}"; do
      measure_one "cold-matched" "${t}-matched4" "$t" "matched4" "$tool" "$WORKERS" "$RUNS"
    done
  done

  # A2: Universal Arithmetic + Comparison core (all 7 tools supporting mutator filtering)
  for t in small mutator uuid; do
    target_enabled "$t" || continue
    echo
    echo "--- A2: ${t}-matched-core (arithmetic + comparison core across tools) ---"
    for tool in "${SELECTED_TOOLS[@]}"; do
      measure_one "cold-matched" "${t}-matched-core" "$t" "matched-core" "$tool" "$WORKERS" "$RUNS"
    done
  done

  # A3: 14-op Ooze parity on google/uuid
  if target_enabled "uuid"; then
    echo
    echo "--- A3: uuid-ooze14 (exact 14-operator intersection: gomutants vs ooze) ---"
    for tool in "${SELECTED_TOOLS[@]}"; do
      measure_one "cold-matched" "uuid-ooze14" "uuid" "ooze14" "$tool" "$WORKERS" "$RUNS"
    done
  fi
fi

# =============================================================================
# Track B: Cold Out-of-the-Box Default Catalogs
# =============================================================================
if has_csv_item "$TRACKS_FILTER" "cold-defaults"; then
  echo
  echo "================ TRACK B: Cold Default Catalogs ================"
  for t in small mutator uuid multipkg cobra; do
    target_enabled "$t" || continue
    prune_gocache
    local_runs="$RUNS"
    [[ "$t" == "cobra" || "$t" == "multipkg" || "$t" == "uuid" ]] && local_runs="$LARGE_RUNS"
    echo
    echo "--- B: ${t}-defaults (default catalog, strongest native flags, runs=${local_runs}) ---"
    for tool in "${SELECTED_TOOLS[@]}"; do
      [[ "$t" == "cobra" ]] && prune_gocache
      measure_one "cold-defaults" "${t}-defaults" "$t" "$MODE_DEFAULTS" "$tool" "$WORKERS" "$local_runs"
    done
  done
fi

# =============================================================================
# Track D: Concurrency Scaling (W = 1, 2, 4, WORKERS on internal/mutator)
# =============================================================================
if has_csv_item "$TRACKS_FILTER" "scaling" && target_enabled "mutator"; then
  echo
  echo "================ TRACK D: Concurrency Scaling (internal/mutator) ================"
  for w in 1 2 4 "$WORKERS"; do
    echo
    echo "--- D: mutator-scale-w${w} (matched-core / defaults for gomu, W=${w}) ---"
    for tool in "${SELECTED_TOOLS[@]}"; do
      mode="matched-core"
      [[ "$tool" == "gomu" ]] && mode="$MODE_DEFAULTS"
      measure_one "scaling" "mutator-scale-w${w}" "mutator" "$mode" "$tool" "$w" "$RUNS"
    done
  done
fi

# =============================================================================
# Track E: Resource Footprint & Timeout Sensitivity
# =============================================================================
if has_csv_item "$TRACKS_FILTER" "resources"; then
  echo
  echo "================ TRACK E: Resources & Timeout Sensitivity ================"
  if target_enabled "mutator"; then
    echo
    echo "--- E1: mutator-resources (Peak RSS, User+Sys CPU at W=${WORKERS}) ---"
    for tool in "${SELECTED_TOOLS[@]}"; do
      mode="matched-core"
      [[ "$tool" == "gomu" ]] && mode="$MODE_DEFAULTS"
      measure_one "resources" "mutator-resources" "mutator" "$mode" "$tool" "$WORKERS" 1
    done
  fi

  if target_enabled "small"; then
    echo
    echo "--- E2: small-timeout-default (default tool timeout under W=${WORKERS} contention) ---"
    for tool in "${SELECTED_TOOLS[@]}"; do
      measure_one "timeout-cliff" "small-timeout-default" "small" "$MODE_DEFAULTS" "$tool" "$WORKERS" 1 "timeout_default=1"
    done
  fi
fi

echo
echo "Rendering benchmark summary..."
python3 "$BENCH_ROOT/summarize.py" --out-dir "$OUT_DIR" --results-md "$BENCH_ROOT/results.md"
