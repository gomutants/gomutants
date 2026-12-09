#!/usr/bin/env bash
# Adapter for Gremlins v0.8.0 (with --test-selection enabled as its strongest native mode).

adapter_bin() {
  printf '%s\n' "${GREMLINS:-$(find_tool_bin gremlins)}"
}

adapter_available() {
  [[ -x "$(adapter_bin)" ]]
}

adapter_version() {
  bin_module_version "$(adapter_bin)"
}

adapter_supports() {
  case "$1" in
    defaults|matched4|matched-core|multipkg|parallel|diff|single-mutant) return 0 ;;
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
  local report="${out_prefix}.json"
  local timeout_arg="--timeout-coefficient $tcoef"
  local mode_args=""
  local mutant_id="" base_ref="HEAD"

  for kv in "$@"; do
    case "$kv" in
      timeout_default=1) timeout_arg="" ;;
      mutant_id=*) mutant_id="${kv#mutant_id=}" ;;
      base_ref=*) base_ref="${kv#base_ref=}" ;;
    esac
  done

  case "$mode" in
    defaults) ;;
    matched4)
      mode_args="--increment-decrement=false"
      ;;
    matched-core)
      mode_args="--increment-decrement=false --invert-negatives=false"
      ;;
    diff)
      mode_args="--diff $base_ref"
      ;;
    single)
      mode_args="--mutant \"$mutant_id\""
      ;;
  esac

  # --test-selection + --map-workers gives Gremlins v0.8.0 its strongest native
  # per-test routing mode. Note: --mutant exits non-zero if survivor, so allow
  # normal exit on killed/lived via subshell only in single mode if needed.
  printf '"%s" unleash --silent --test-selection --map-workers %s --workers %s %s %s --output "%s" %s </dev/null' \
    "$bin" "$workers" "$workers" "$timeout_arg" "$mode_args" "$report" "$pkg"
}

adapter_parse() {
  local workdir="$1" out_prefix="$2" workers="$3" dest_json="$4"
  local report="${out_prefix}.json"
  local ver
  ver="$(adapter_version)"
  python3 - "$report" "$dest_json" "$ver" "$workers" <<'PY'
import json, pathlib, sys
report_path, dest_path, ver, workers = sys.argv[1], sys.argv[2], sys.argv[3], int(sys.argv[4])
data = json.loads(pathlib.Path(report_path).read_text())
counts = {"killed": 0, "lived": 0, "not_covered": 0, "not_viable": 0, "timed_out": 0, "error": 0, "skipped": 0}
total = 0
for f in data.get("files") or []:
    for m in f.get("mutations") or []:
        total += 1
        st = m.get("status", "")
        if st == "KILLED":
            counts["killed"] += 1
        elif st == "LIVED":
            counts["lived"] += 1
        elif st == "NOT COVERED":
            counts["not_covered"] += 1
        elif st == "NOT VIABLE":
            counts["not_viable"] += 1
        elif st == "TIMED OUT":
            counts["timed_out"] += 1
        elif st in ("ERROR", "ERRORED"):
            counts["error"] += 1
        else:
            counts["skipped"] += 1
out = {"tool": "gremlins", "version": ver, "effective_workers": workers, "total": total, **counts, "capped": False}
pathlib.Path(dest_path).write_text(json.dumps(out, indent=2) + "\n")
PY
}

adapter_first_mutant_id() {
  local out_prefix="$1"
  jq -r '[.files[].mutations[] | select(.status=="KILLED")][0].id // empty' "${out_prefix}.json"
}
