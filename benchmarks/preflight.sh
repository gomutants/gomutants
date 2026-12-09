#!/usr/bin/env bash
# Preflight compatibility & capability audit for all 8 mutation-testing tools.
#
# Runs an isolated smoke test on a copy of testdata/simple (placed under ./simple
# so Go's testdata exclusion never interferes), verifies normalized verdict JSON,
# verifies working-tree cleanliness, and writes benchmarks/out/preflight.json.

set -euo pipefail

BENCH_ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
REPO_ROOT="$(cd "$BENCH_ROOT/.." && pwd)"
OUT_DIR="$BENCH_ROOT/out"
PREFLIGHT_DIR="$OUT_DIR/preflight"
mkdir -p "$PREFLIGHT_DIR"

# shellcheck source=adapters/common.sh
source "$BENCH_ROOT/adapters/common.sh"

WORKERS="${WORKERS:-4}"
TIMEOUT_COEF="${TIMEOUT_COEF:-50}"
ALL_TOOLS=(gomutants gremlins mutago gooze ooze go-mutesting gomu turango)

# Always build current gomutants binary if missing.
if [[ ! -x "$REPO_ROOT/bin/gomutants" ]]; then
  echo "Building gomutants..."
  (cd "$REPO_ROOT" && go build -o "$REPO_ROOT/bin/gomutants" .)
fi

WORK_ROOT="$(mktemp -d "$PREFLIGHT_DIR/work.XXXXXX")"
cleanup() {
  case "$WORK_ROOT" in
    "$PREFLIGHT_DIR"/work.*) rm -rf -- "$WORK_ROOT" ;;
    *) ;;
  esac
}
trap cleanup EXIT

make_simple_fixture() {
  local dir="$1"
  mkdir -p "$dir/simple"
  cp "$REPO_ROOT"/testdata/simple/*.go "$dir/simple/"
  (
    cd "$dir"
    go mod init example.com/bench >/dev/null 2>&1
    git init -q
    git config user.email "bench@gomutants.local"
    git config user.name "bench"
    git config commit.gpgsign false
    git add -A
    git commit -q -m "baseline"
    go test ./simple >/dev/null 2>&1
  )
}

RESULTS_NDJSON="$PREFLIGHT_DIR/results.ndjson"
: > "$RESULTS_NDJSON"

echo "Running preflight audit (Go: $(go version | awk '{print $3, $4}'))..."
echo

for tool in "${ALL_TOOLS[@]}"; do
  # Run each tool check in a subshell so sourced adapter functions never collide.
  (
    # shellcheck source=/dev/null
    source "$BENCH_ROOT/adapters/${tool}.sh"

    if ! adapter_available; then
      printf "%-14s SKIP (not installed)\n" "$tool"
      python3 - "$tool" >> "$RESULTS_NDJSON" <<'PY'
import json, sys
print(json.dumps({"tool": sys.argv[1], "available": False, "smoke_ok": False, "reason": "not installed"}))
PY
      exit 0
    fi

    ver="$(adapter_version)"
    wdir="$WORK_ROOT/$tool"
    make_simple_fixture "$wdir"
    adapter_prepare "$wdir" "./simple" "defaults"
    # Commit any prepared files (e.g. ooze mutation_test.go + go.mod) so cleanliness check tests runtime mutation safety.
    (cd "$wdir" && git add -A && git diff --cached --quiet || git commit -q -m "adapter prep")

    out_prefix="$PREFLIGHT_DIR/${tool}-smoke"
    verdict_json="$PREFLIGHT_DIR/${tool}-verdict.json"
    cmd="$(adapter_cmd "$wdir" "./simple" "defaults" "$WORKERS" "$TIMEOUT_COEF" "$out_prefix")"
    eff_w="$(adapter_effective_workers "$WORKERS")"

    smoke_ok="false"
    smoke_err=""
    t0="$(python3 -c 'import time; print(time.time())')"
    if (cd "$wdir" && eval "$cmd") >"$PREFLIGHT_DIR/${tool}-run.log" 2>&1; then
      if adapter_parse "$wdir" "$out_prefix" "$eff_w" "$verdict_json" 2>>"$PREFLIGHT_DIR/${tool}-run.log"; then
        smoke_ok="true"
      else
        smoke_err="parse_failed"
      fi
    else
      smoke_err="exec_failed"
    fi
    t1="$(python3 -c 'import time; print(time.time())')"
    elapsed="$(python3 -c "print(round($t1 - $t0, 2))")"

    # Check whether tracked source files were left modified (ignore untracked report files).
    dirty_tracked="$(git -C "$wdir" diff --name-only || true)"
    clean_tree="true"
    [[ -n "$dirty_tracked" ]] && clean_tree="false"

    # Check matched-core smoke as well if supported.
    matched_core_ok="null"
    matched_core_total="0"
    if [[ "$smoke_ok" == "true" ]] && adapter_supports "matched-core"; then
      wdir_mc="$WORK_ROOT/${tool}-mc"
      make_simple_fixture "$wdir_mc"
      adapter_prepare "$wdir_mc" "./simple" "matched-core"
      (cd "$wdir_mc" && git add -A && git diff --cached --quiet || git commit -q -m "adapter prep")
      mc_prefix="$PREFLIGHT_DIR/${tool}-mc"
      mc_json="$PREFLIGHT_DIR/${tool}-mc-verdict.json"
      mc_cmd="$(adapter_cmd "$wdir_mc" "./simple" "matched-core" "$WORKERS" "$TIMEOUT_COEF" "$mc_prefix")"
      if (cd "$wdir_mc" && eval "$mc_cmd") >"$PREFLIGHT_DIR/${tool}-mc-run.log" 2>&1 \
         && adapter_parse "$wdir_mc" "$mc_prefix" "$eff_w" "$mc_json" 2>>"$PREFLIGHT_DIR/${tool}-mc-run.log"; then
        matched_core_ok="true"
        matched_core_total="$(jq -r '.total' "$mc_json")"
      else
        matched_core_ok="false"
      fi
    fi

    caps=""
    for c in defaults matched4 matched-core ooze14 multipkg parallel diff cache single-mutant; do
      if adapter_supports "$c"; then
        caps="${caps:+$caps,}$c"
      fi
    done

    python3 - "$tool" "$ver" "$smoke_ok" "$smoke_err" "$elapsed" "$clean_tree" "$eff_w" "$verdict_json" "$matched_core_ok" "$matched_core_total" "$caps" >> "$RESULTS_NDJSON" <<'PY'
import json, pathlib, sys
tool, ver, smoke_ok, smoke_err, elapsed, clean_tree, eff_w, vpath, mc_ok, mc_tot, caps = sys.argv[1:12]
verdict = json.loads(pathlib.Path(vpath).read_text()) if (smoke_ok == "true" and pathlib.Path(vpath).exists()) else None
row = {
    "tool": tool,
    "available": True,
    "version": ver,
    "effective_workers_at_4": int(eff_w),
    "smoke_ok": smoke_ok == "true",
    "smoke_error": smoke_err or None,
    "smoke_seconds": float(elapsed),
    "clean_tree": clean_tree == "true",
    "smoke_verdict": verdict,
    "matched_core_ok": None if mc_ok == "null" else (mc_ok == "true"),
    "matched_core_total": int(mc_tot),
    "capabilities": [c for c in caps.split(",") if c],
}
print(json.dumps(row))
PY

    if [[ "$smoke_ok" == "true" ]]; then
      tot="$(jq -r '.total' "$verdict_json")"
      kil="$(jq -r '.killed' "$verdict_json")"
      liv="$(jq -r '.lived' "$verdict_json")"
      printf "%-14s OK   (%5.2fs | default: %3d total, %3d killed, %2d lived | matched-core: %s [%s] | clean: %s)\n" \
        "$tool" "$elapsed" "$tot" "$kil" "$liv" "$matched_core_ok" "$matched_core_total" "$clean_tree"
    else
      printf "%-14s FAIL (%s; see %s)\n" "$tool" "$smoke_err" "$PREFLIGHT_DIR/${tool}-run.log"
    fi
  )
done

# Assemble preflight.json
python3 - "$RESULTS_NDJSON" "$OUT_DIR/preflight.json" <<'PY'
import datetime, json, pathlib, platform, subprocess, sys
rows = [json.loads(line) for line in pathlib.Path(sys.argv[1]).read_text().splitlines() if line.strip()]
go_ver = subprocess.check_output(["go", "version"], text=True).strip()
doc = {
    "generated_utc": datetime.datetime.now(datetime.timezone.utc).strftime("%Y-%m-%dT%H:%M:%SZ"),
    "host": f"{platform.system()} {platform.machine()}",
    "go_version": go_ver,
    "tools": rows,
}
pathlib.Path(sys.argv[2]).write_text(json.dumps(doc, indent=2) + "\n")
PY

echo
echo "Wrote $OUT_DIR/preflight.json"
