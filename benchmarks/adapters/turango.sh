#!/usr/bin/env bash
# Adapter for turango (go test drop-in shim, -mutatescope=impact, file-level parallelism).

adapter_bin() {
  printf '%s\n' "${TURANGO:-$(find_tool_bin turango)}"
}

adapter_available() {
  [[ -x "$(adapter_bin)" ]]
}

adapter_version() {
  bin_module_version "$(adapter_bin)"
}

adapter_supports() {
  case "$1" in
    defaults|matched-core|multipkg|parallel|cache|single-mutant) return 0 ;;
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
  local out_dir="${out_prefix}-turango"
  local extra_args=""
  local extra_cache="" mutant_id=""

  for kv in "$@"; do
    case "$kv" in
      cache_path=*) extra_cache="${kv#cache_path=}" ;;
      mutant_id=*) mutant_id="${kv#mutant_id=}" ;;
    esac
  done

  case "$mode" in
    defaults) ;;
    matched-core)
      # operator/binary covers arithmetic + comparison + logical binary ops;
      # operator/boundary covers < <-> <=, > <-> >=.
      extra_args="-mutateoperators=operator/binary,operator/boundary"
      ;;
    cache-prime|cache-warm)
      extra_args="-mutatecache=\"$extra_cache\""
      ;;
    single)
      extra_args="-mutatecache=\"$extra_cache\" -mutatemutant=\"$mutant_id\""
      ;;
  esac

  local prep="rm -rf \"$out_dir\""
  if [[ -n "$extra_cache" ]]; then
    prep="mkdir -p \"$extra_cache\" && $prep"
  fi

  printf '%s && "%s" test -mutate=. -mutatescope=impact -mutateparallel=%s %s -mutateoutput="%s" %s </dev/null >"%s.log" 2>&1' \
    "$prep" "$bin" "$workers" "$extra_args" "$out_dir" "$pkg" "$out_prefix"
}

adapter_parse() {
  local workdir="$1" out_prefix="$2" workers="$3" dest_json="$4"
  local report="${out_prefix}-turango/mutate-report.json"
  local ver
  ver="$(adapter_version)"
  python3 - "$report" "$dest_json" "$ver" "$workers" <<'PY'
import json, pathlib, sys
report_path, dest_path, ver, workers = sys.argv[1], sys.argv[2], sys.argv[3], int(sys.argv[4])
data = json.loads(pathlib.Path(report_path).read_text())
counts = {"killed": 0, "lived": 0, "not_covered": 0, "not_viable": 0, "timed_out": 0, "error": 0, "skipped": 0}
mutants = data.get("Mutants") or []
total = len(mutants)
for m in mutants:
    st = (m.get("Status") or "").lower()
    if st == "killed":
        counts["killed"] += 1
    elif st in ("survived", "lived"):
        counts["lived"] += 1
    elif st in ("uncovered", "not_covered", "not covered"):
        counts["not_covered"] += 1
    elif st in ("not_viable", "not viable", "unviable", "compile_error"):
        counts["not_viable"] += 1
    elif st in ("timeout", "timed_out", "timed out"):
        counts["timed_out"] += 1
    elif st in ("error", "errored"):
        counts["error"] += 1
    else:
        counts["skipped"] += 1
out = {"tool": "turango", "version": ver, "effective_workers": workers, "total": total, **counts, "capped": False}
pathlib.Path(dest_path).write_text(json.dumps(out, indent=2) + "\n")
PY
}

adapter_first_mutant_id() {
  local out_prefix="$1"
  jq -r '[.Mutants[] | select(.Status=="killed" or .Status=="survived")][0].ID // empty' "${out_prefix}-turango/mutate-report.json"
}
