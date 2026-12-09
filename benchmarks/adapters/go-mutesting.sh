#!/usr/bin/env bash
# Adapter for avito-tech/go-mutesting (sequential, in-place rewrite + restore).

adapter_bin() {
  printf '%s\n' "${GO_MUTESTING:-$(find_tool_bin go-mutesting)}"
}

adapter_available() {
  [[ -x "$(adapter_bin)" ]]
}

adapter_version() {
  bin_module_version "$(adapter_bin)"
}

adapter_supports() {
  case "$1" in
    defaults|matched-core|multipkg) return 0 ;;
    *) return 1 ;;
  esac
}

# go-mutesting has no native --workers flag; always runs sequentially.
adapter_effective_workers() {
  echo "1"
}

adapter_prepare() {
  return 0
}

_gomutesting_disable_except() {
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
  local exec_timeout="${GO_MUTESTING_TIMEOUT:-30}"
  local mode_args=""

  for kv in "$@"; do
    case "$kv" in
      timeout_default=1) exec_timeout="10" ;;
    esac
  done

  case "$mode" in
    defaults) ;;
    matched-core)
      mode_args="$(_gomutesting_disable_except "arithmetic/base expression/comparison")"
      ;;
  esac

  printf 'rm -f report.json && "%s" --exec-timeout=%s %s %s </dev/null >"%s.log" 2>&1 && cp report.json "%s.json"' \
    "$bin" "$exec_timeout" "$mode_args" "$pkg" "$out_prefix" "$out_prefix"
}

adapter_parse() {
  local workdir="$1" out_prefix="$2" workers="$3" dest_json="$4"
  local report="${out_prefix}.json"
  local ver
  ver="$(adapter_version)"
  python3 - "$report" "$dest_json" "$ver" <<'PY'
import json, pathlib, sys
report_path, dest_path, ver = sys.argv[1], sys.argv[2], sys.argv[3]
data = json.loads(pathlib.Path(report_path).read_text())
st = data.get("stats") or {}
killed = int(st.get("killedCount", 0))
lived = int(st.get("escapedCount", 0))
not_cov = int(st.get("notCoveredCount", 0))
timed_out = int(st.get("timeOutCount", 0))
err = int(st.get("errorCount", 0))
skipped = int(st.get("skippedCount", 0))
total = int(st.get("totalMutantsCount", 0))
known = killed + lived + not_cov + timed_out + err + skipped
if total == 0:
    total = known
elif total > known:
    skipped += (total - known)
out = {
    "tool": "go-mutesting",
    "version": ver,
    "effective_workers": 1,
    "total": total,
    "killed": killed,
    "lived": lived,
    "not_covered": not_cov,
    "not_viable": 0,
    "timed_out": timed_out,
    "error": err,
    "skipped": skipped,
    "capped": False,
}
pathlib.Path(dest_path).write_text(json.dumps(out, indent=2) + "\n")
PY
}
