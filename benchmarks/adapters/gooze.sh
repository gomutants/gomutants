#!/usr/bin/env bash
# Adapter for Gooze v1.8.0 (overlay workspace, parallel workers, per-file cache).

adapter_bin() {
  printf '%s\n' "${GOOZE:-$(find_tool_bin gooze)}"
}

adapter_available() {
  [[ -x "$(adapter_bin)" ]]
}

adapter_version() {
  bin_module_version "$(adapter_bin)"
}

adapter_supports() {
  case "$1" in
    defaults|matched-core|multipkg|parallel|diff|cache) return 0 ;;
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
  local report_dir="${out_prefix}-reports"
  local cache_arg="--no-cache"
  local mode_args=""
  local base_ref="HEAD"
  local extra_cache=""

  for kv in "$@"; do
    case "$kv" in
      cache_path=*) extra_cache="${kv#cache_path=}" ;;
      base_ref=*) base_ref="${kv#base_ref=}" ;;
    esac
  done

  case "$mode" in
    defaults) ;;
    matched-core)
      mode_args="--mutagens arithmetic,comparison"
      ;;
    diff)
      mode_args="--diff $base_ref"
      ;;
    cache-prime)
      cache_arg=""
      report_dir="${extra_cache:-$report_dir}"
      ;;
    cache-warm)
      cache_arg=""
      report_dir="${extra_cache:-$report_dir}"
      ;;
  esac

  # CI=true and </dev/null prevent interactive TUI; --no-update-check prevents network calls.
  # --go-cache shared lets Gooze reuse the warmed Go build cache just like other tools.
  if [[ "$mode" == "cache-warm" ]]; then
    printf 'CI=true "%s" run --no-update-check -p %s --go-cache shared %s %s -o "%s" %s </dev/null >"%s.log" 2>&1' \
      "$bin" "$workers" "$cache_arg" "$mode_args" "$report_dir" "$pkg" "$out_prefix"
  else
    printf 'rm -rf "%s" && CI=true "%s" run --no-update-check -p %s --go-cache shared %s %s -o "%s" %s </dev/null >"%s.log" 2>&1' \
      "$report_dir" "$bin" "$workers" "$cache_arg" "$mode_args" "$report_dir" "$pkg" "$out_prefix"
  fi
}

adapter_parse() {
  local workdir="$1" out_prefix="$2" workers="$3" dest_json="$4"
  local report_dir="${GOOZE_REPORT_DIR:-${out_prefix}-reports}"
  local bin ver
  bin="$(adapter_bin)"
  ver="$(adapter_version)"

  # Use `gooze report view --format metrics` for exact status totals; fall back to log summary.
  # Note: subset runs (--mutagens / --diff) write their reports under <report_dir>/run.
  local metrics_out="" view_dir="$report_dir"
  if [[ -d "$report_dir/run" ]]; then
    view_dir="$report_dir/run"
  fi
  if [[ -d "$view_dir" ]]; then
    metrics_out="$(cd "$workdir" && "$bin" report view --no-update-check -o "$view_dir" --format metrics 2>/dev/null || true)"
  fi

  python3 - "$metrics_out" "${out_prefix}.log" "$dest_json" "$ver" "$workers" <<'PY'
import json, pathlib, re, sys
metrics_text, log_path, dest_path, ver, workers = sys.argv[1], sys.argv[2], sys.argv[3], sys.argv[4], int(sys.argv[5])

vals = {}
for line in metrics_text.splitlines():
    parts = line.strip().split()
    if len(parts) >= 2:
        try:
            vals[parts[0]] = float(parts[1])
        except ValueError:
            pass

def pick(*keys):
    for k in keys:
        if k in vals:
            return int(round(vals[k]))
    return 0

if vals:
    killed = pick("gooze_mutants_killed", "gooze_diff_mutants_killed", "gooze_killed")
    lived = pick("gooze_mutants_survived", "gooze_diff_mutants_survived", "gooze_survived")
    not_cov = pick("gooze_mutants_not_covered", "gooze_diff_mutants_not_covered", "gooze_not_covered")
    not_via = pick("gooze_mutants_compile_error", "gooze_mutants_build_error", "gooze_mutants_not_viable", "gooze_diff_mutants_compile_error", "gooze_diff_mutants_build_error")
    timed_out = pick("gooze_mutants_timeout", "gooze_mutants_timed_out", "gooze_diff_mutants_timeout", "gooze_diff_mutants_timed_out")
    err = pick("gooze_mutants_error", "gooze_diff_mutants_error")
    skipped = pick("gooze_mutants_skipped", "gooze_mutants_ignored", "gooze_diff_mutants_skipped", "gooze_diff_mutants_ignored")
    total = pick("gooze_mutants_total", "gooze_diff_mutants_total")
    known_sum = killed + lived + not_cov + not_via + timed_out + err + skipped
    if total == 0:
        total = known_sum
    elif total > known_sum:
        skipped += (total - known_sum)
else:
    text = pathlib.Path(log_path).read_text(errors="replace") if pathlib.Path(log_path).exists() else ""
    killed = lived = not_cov = not_via = timed_out = err = skipped = 0
    m = re.search(r"(\d+)\s+killed,\s+(\d+)\s+survived", text)
    if m:
        killed, lived = int(m.group(1)), int(m.group(2))
    m_to = re.search(r"(\d+)\s+timed?\s*out", text)
    if m_to:
        timed_out = int(m_to.group(1))
    m_nc = re.search(r"(\d+)\s+not\s+covered", text)
    if m_nc:
        not_cov = int(m_nc.group(1))
    m_be = re.search(r"(\d+)\s+(?:build|compile)\s+error", text)
    if m_be:
        not_via = int(m_be.group(1))
    total = killed + lived + not_cov + not_via + timed_out + err + skipped

out = {
    "tool": "gooze",
    "version": ver,
    "effective_workers": workers,
    "total": total,
    "killed": killed,
    "lived": lived,
    "not_covered": not_cov,
    "not_viable": not_via,
    "timed_out": timed_out,
    "error": err,
    "skipped": skipped,
    "capped": False,
}
pathlib.Path(dest_path).write_text(json.dumps(out, indent=2) + "\n")
PY
}
