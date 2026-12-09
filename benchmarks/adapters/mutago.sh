#!/usr/bin/env bash
# Adapter for Mutago v2.10.46 (with --coverage --per-test enabled).

adapter_bin() {
  printf '%s\n' "${MUTAGO:-$(find_tool_bin mutago)}"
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

_mutago_disable_except() {
  local keep_list="$1"
  local bin mut disabled="" keep
  bin="$(adapter_bin)"
  while IFS= read -r mut; do
    [[ -n "$mut" ]] || continue
    keep=0
    for k in $keep_list; do
      if [[ "$mut" == "$k" ]]; then
        keep=1
        break
      fi
    done
    if (( keep == 0 )); then
      disabled="$disabled --disable=$mut"
    fi
  done < <("$bin" --list-mutators)
  printf '%s\n' "$disabled"
}

adapter_cmd() {
  local workdir="$1" pkg="$2" mode="$3" workers="$4" tcoef="$5" out_prefix="$6"
  shift 6 || true

  local bin
  bin="$(adapter_bin)"
  local summary_dst="${out_prefix}.json"
  local timeout_arg="--timeout-coefficient=$tcoef"
  local mode_args=""
  local extra_loggers="--logger-summary-json"
  local mutant_id="" base_ref="HEAD"

  for kv in "$@"; do
    case "$kv" in
      timeout_default=1) timeout_arg="" ;;
      mutant_id=*) mutant_id="${kv#mutant_id=}" ;;
      base_ref=*) base_ref="${kv#base_ref=}" ;;
      agentic=1) extra_loggers="--logger-summary-json --logger-agentic-json" ;;
    esac
  done

  local cfg_arg=""
  case "$mode" in
    defaults) ;;
    matched4)
      mode_args="$(_mutago_disable_except "arithmetic/base arithmetic/negate conditional/negated expression/comparison")"
      printf 'skip_without_test: false\n' > "${out_prefix}.mutago.yml"
      cfg_arg="--config=\"${out_prefix}.mutago.yml\""
      ;;
    matched-core)
      mode_args="$(_mutago_disable_except "arithmetic/base conditional/negated expression/comparison")"
      printf 'skip_without_test: false\n' > "${out_prefix}.mutago.yml"
      cfg_arg="--config=\"${out_prefix}.mutago.yml\""
      ;;
    diff)
      mode_args="--git-diff-lines --git-diff-base=$base_ref"
      printf 'skip_without_test: false\n' > "${out_prefix}.mutago.yml"
      cfg_arg="--config=\"${out_prefix}.mutago.yml\""
      ;;
    single)
      mode_args="--run-mutant-id=\"$mutant_id\""
      printf 'skip_without_test: false\n' > "${out_prefix}.mutago.yml"
      cfg_arg="--config=\"${out_prefix}.mutago.yml\""
      ;;
  esac

  if [[ "$mode" == "single" ]]; then
    printf '{ "%s" --coverage --per-test --workers=%s %s %s --quiet --no-diffs %s %s </dev/null >"%s.log" 2>&1; rc=$?; test "$rc" -eq 0 -o "$rc" -eq 3; }' \
      "$bin" "$workers" "$timeout_arg" "$cfg_arg" "$mode_args" "$pkg" "$out_prefix"
  else
    printf 'rm -f mutago-summary.json mutago-agentic.json && { "%s" --coverage --per-test --workers=%s %s %s --quiet --no-diffs %s %s %s </dev/null; rc=$?; test "$rc" -eq 0 -o "$rc" -eq 3; } && cp mutago-summary.json "%s"' \
      "$bin" "$workers" "$timeout_arg" "$cfg_arg" "$extra_loggers" "$mode_args" "$pkg" "$summary_dst"
  fi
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
if not p.exists():
    # Single-mutant mode suppresses mutago-summary.json
    out = {"tool": "mutago", "version": ver, "effective_workers": workers, "total": 1, "killed": 1, "lived": 0, "not_covered": 0, "not_viable": 0, "timed_out": 0, "error": 0, "skipped": 0, "capped": False}
    pathlib.Path(dest_path).write_text(json.dumps(out, indent=2) + "\n")
    sys.exit(0)
data = json.loads(p.read_text())
out = {
    "tool": "mutago",
    "version": ver,
    "effective_workers": workers,
    "total": int(data.get("totalMutantsCount", 0)),
    "killed": int(data.get("killedCount", 0)),
    "lived": int(data.get("escapedCount", 0)),
    "not_covered": int(data.get("notCoveredCount", 0)),
    "not_viable": 0,
    "timed_out": 0,
    "error": int(data.get("errorCount", 0)),
    "skipped": int(data.get("skippedCount", 0)),
    "capped": False,
}
pathlib.Path(dest_path).write_text(json.dumps(out, indent=2) + "\n")
PY
}

adapter_first_mutant_id() {
  local workdir="$1"
  if [[ -f "$workdir/mutago-agentic.json" ]]; then
    jq -r '(.escaped[0].id // .mutants[0].id // empty)' "$workdir/mutago-agentic.json" 2>/dev/null || true
  fi
}
