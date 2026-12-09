#!/usr/bin/env bash
# Shared helpers for benchmark competitor adapters.

BENCH_ROOT="${BENCH_ROOT:-$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)}"
REPO_ROOT="${REPO_ROOT:-$(cd "$BENCH_ROOT/.." && pwd)}"
PINNED_BIN_DIR="${PINNED_BIN_DIR:-$BENCH_ROOT/bin}"
OUT_DIR="${OUT_DIR:-$BENCH_ROOT/out}"

find_tool_bin() {
  local name="$1"
  local pinned="$PINNED_BIN_DIR/$name"
  if [[ -x "$pinned" ]]; then
    printf '%s\n' "$pinned"
  else
    command -v "$name" 2>/dev/null || true
  fi
}

bin_module_version() {
  local binary="$1"
  if [[ ! -x "$binary" ]]; then
    echo "missing"
    return
  fi
  go version -m "$binary" 2>/dev/null | awk '$1 == "mod" { print $2 " " $3; exit }'
}

# Run a command with a wall-clock timeout cap (seconds) without relying on GNU
# timeout (macOS ships without `timeout` by default). Exits 124 on cap.
run_with_cap() {
  local max_sec="$1"
  shift
  if (( max_sec <= 0 )); then
    "$@"
    return $?
  fi
  python3 - "$max_sec" "$@" <<'PY'
import os, signal, subprocess, sys
timeout = int(sys.argv[1])
cmd = sys.argv[2:]
proc = subprocess.Popen(cmd, start_new_session=True)
try:
    rc = proc.wait(timeout=timeout)
    sys.exit(rc)
except subprocess.TimeoutExpired:
    try:
        os.killpg(proc.pid, signal.SIGKILL)
    except ProcessLookupError:
        pass
    proc.wait()
    sys.exit(124)
PY
}

# Write a normalized verdict JSON file.
write_verdict_json() {
  local dest="$1"
  python3 - "$dest" "${@:2}" <<'PY'
import json, pathlib, sys
dest = pathlib.Path(sys.argv[1])
data = {}
for arg in sys.argv[2:]:
    k, v = arg.split("=", 1)
    if v in ("true", "false"):
        data[k] = (v == "true")
    elif v.lstrip("-").isdigit():
        data[k] = int(v)
    else:
        try:
            data[k] = float(v) if "." in v else v
        except ValueError:
            data[k] = v
dest.parent.mkdir(parents=True, exist_ok=True)
dest.write_text(json.dumps(data, indent=2) + "\n")
PY
}
