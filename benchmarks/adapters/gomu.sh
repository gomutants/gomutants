#!/usr/bin/env bash
# Adapter for gomu v0.3.0 (overlay execution, parallel workers, incremental history).

adapter_bin() {
  printf '%s\n' "${GOMU:-$(find_tool_bin gomu)}"
}

adapter_available() {
  [[ -x "$(adapter_bin)" ]]
}

adapter_version() {
  bin_module_version "$(adapter_bin)"
}

# gomu v0.3.0 has no CLI mutator filter flag; participates in defaults, multipkg,
# parallel scaling, diff, and cache tracks.
adapter_supports() {
  case "$1" in
    defaults|multipkg|parallel|diff|cache) return 0 ;;
    *) return 1 ;;
  esac
}

adapter_effective_workers() {
  printf '%s\n' "$1"
}

adapter_prepare() {
  return 0
}

adapter_cmd() {
  local workdir="$1" pkg="$2" mode="$3" workers="$4" tcoef="$5" out_prefix="$6"
  shift 6 || true

  local bin
  bin="$(adapter_bin)"
  local inc_arg="--incremental=false"
  local extra_args=""
  local timeout_sec="60"
  local base_ref="HEAD"

  for kv in "$@"; do
    case "$kv" in
      timeout_default=1) timeout_sec="30" ;;
      base_ref=*) base_ref="${kv#base_ref=}" ;;
    esac
  done

  local prep="rm -f mutation-report.json"
  case "$mode" in
    defaults) ;;
    diff)
      prep="rm -f mutation-report.json .gomu_history.json"
      inc_arg="--incremental=true"
      extra_args="--base-sha $base_ref"
      ;;
    cache-prime|cache-warm)
      inc_arg="--incremental=true"
      ;;
  esac

  # Strip trailing /... because gomu takes a directory path (walks recursively).
  local gomu_target="${pkg%/...}"
  [[ -z "$gomu_target" ]] && gomu_target="."

  printf '%s && "%s" run %s --fail-on-gate=false --workers %s --timeout %s --output json %s %s </dev/null >"%s.log" 2>&1 && (test -f mutation-report.json && cp mutation-report.json "%s.json" || rm -f "%s.json")' \
    "$prep" "$bin" "$inc_arg" "$workers" "$timeout_sec" "$extra_args" "$gomu_target" "$out_prefix" "$out_prefix" "$out_prefix"
}

adapter_parse() {
  local workdir="$1" out_prefix="$2" workers="$3" dest_json="$4"
  local report="${out_prefix}.json"
  local ver
  ver="$(adapter_version)"
  python3 - "$report" "$dest_json" "$ver" "$workers" <<'PY'
import json, pathlib, sys
report_path, dest_path, ver, workers = sys.argv[1], sys.argv[2], sys.argv[3], int(sys.argv[4])
p = pathlib.Path(report_path)
counts = {"killed": 0, "lived": 0, "not_covered": 0, "not_viable": 0, "timed_out": 0, "error": 0, "skipped": 0}
total = 0
if p.exists():
    data = json.loads(p.read_text())
    results = data.get("results") or []
    # Count directly from results[].status because gomu v0.3.0 leaves top-level killedMutants=0.
    for r in results:
        total += 1
        st = (r.get("status") or "").upper()
        if st == "KILLED":
            counts["killed"] += 1
        elif st in ("SURVIVED", "LIVED", "ESCAPED"):
            counts["lived"] += 1
        elif st in ("NOT_COVERED", "UNCOVERED"):
            counts["not_covered"] += 1
        elif st in ("NOT_VIABLE", "COMPILE_ERROR", "UNVIABLE"):
            counts["not_viable"] += 1
        elif st in ("TIMED_OUT", "TIMEOUT"):
            counts["timed_out"] += 1
        elif st in ("ERROR", "ERRORED"):
            counts["error"] += 1
        else:
            counts["skipped"] += 1
out = {"tool": "gomu", "version": ver, "effective_workers": workers, "total": total, **counts, "capped": False}
pathlib.Path(dest_path).write_text(json.dumps(out, indent=2) + "\n")
PY
}
