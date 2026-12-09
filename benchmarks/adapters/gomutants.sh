#!/usr/bin/env bash
# Adapter for gomutants (repo HEAD).

adapter_bin() {
  printf '%s\n' "${GOMUTANTS:-$REPO_ROOT/bin/gomutants}"
}

adapter_available() {
  [[ -x "$(adapter_bin)" ]]
}

adapter_version() {
  "$(adapter_bin)" --version 2>&1 | head -n 1
}

adapter_supports() {
  case "$1" in
    defaults|matched4|matched-core|ooze14|multipkg|parallel|diff|cache|single-mutant) return 0 ;;
    *) return 1 ;;
  esac
}

adapter_effective_workers() {
  printf '%s\n' "$1"
}

adapter_prepare() {
  return 0
}

# Args: workdir pkg_pattern mode workers timeout_coef out_prefix [extra_kv...]
adapter_cmd() {
  local workdir="$1" pkg="$2" mode="$3" workers="$4" tcoef="$5" out_prefix="$6"
  shift 6 || true

  local bin
  bin="$(adapter_bin)"
  local report="${out_prefix}.json"
  local cache_arg="--cache=off"
  local timeout_arg="--timeout-coefficient $tcoef"
  local mode_args=""
  local extra_cache="" mutant_id="" base_ref="HEAD"

  for kv in "$@"; do
    case "$kv" in
      timeout_default=1) timeout_arg="" ;;
      cache_path=*) extra_cache="${kv#cache_path=}" ;;
      mutant_id=*) mutant_id="${kv#mutant_id=}" ;;
      base_ref=*) base_ref="${kv#base_ref=}" ;;
    esac
  done

  case "$mode" in
    defaults) ;;
    matched4)
      mode_args="--only ARITHMETIC_BASE,CONDITIONALS_BOUNDARY,CONDITIONALS_NEGATION,INVERT_NEGATIVES"
      ;;
    matched-core)
      mode_args="--only ARITHMETIC_BASE,CONDITIONALS_BOUNDARY,CONDITIONALS_NEGATION"
      ;;
    ooze14)
      mode_args="--only ARITHMETIC_BASE,REMOVE_SELF_ASSIGNMENTS,INVERT_ASSIGNMENTS,INVERT_BITWISE,CONDITIONALS_BOUNDARY,CONDITIONALS_NEGATION,EXPRESSION_REMOVE,FLOAT_DECREMENT,FLOAT_INCREMENT,INTEGER_DECREMENT,INTEGER_INCREMENT,INVERT_LOOP_CTRL,LOOP_CONDITION,RANGE_BREAK"
      ;;
    diff)
      mode_args="--changed-since $base_ref"
      ;;
    cache-prime|cache-warm)
      cache_arg="--cache \"$extra_cache\""
      ;;
    single)
      cache_arg="--cache \"$extra_cache\""
      mode_args="--run-mutant-id \"$mutant_id\""
      ;;
  esac

  printf '"%s" --workers %s %s %s --quiet %s --output "%s" %s </dev/null' \
    "$bin" "$workers" "$timeout_arg" "$cache_arg" "$mode_args" "$report" "$pkg"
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
        elif st in ("INFRA ERROR", "ERROR"):
            counts["error"] += 1
        else:
            counts["skipped"] += 1
out = {"tool": "gomutants", "version": ver, "effective_workers": workers, "total": total, **counts, "capped": False}
pathlib.Path(dest_path).write_text(json.dumps(out, indent=2) + "\n")
PY
}

adapter_first_mutant_id() {
  local out_prefix="$1"
  jq -r '[.files[].mutations[] | select(.status=="KILLED" or .status=="LIVED")][0].id // empty' "${out_prefix}.json"
}
