#!/usr/bin/env bash
# Installs pinned competitor mutation-testing binaries into benchmarks/bin/,
# pre-fetches the Ooze Go library + its transitive dependencies into the Go
# module cache, and clones pinned external benchmark repos (uuid, cobra).
#
# Continues gracefully if any single upstream tool fails to build and writes a
# summary to stdout and benchmarks/out/install-status.json.

set -euo pipefail

BENCH_ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
BIN_DIR="$BENCH_ROOT/bin"
OUT_DIR="$BENCH_ROOT/out"
LOG_DIR="$OUT_DIR/install-logs"
mkdir -p "$BIN_DIR" "$LOG_DIR"

FORCE_INSTALL="${FORCE_INSTALL:-0}"

# Pinned competitor versions (verified 2026-12-08 via proxy.golang.org).
GREMLINS_PKG="${GREMLINS_PKG:-github.com/go-gremlins/gremlins/cmd/gremlins@v0.8.0}"
MUTAGO_PKG="${MUTAGO_PKG:-github.com/quality-gates/mutago/v2/cmd/mutago@v2.10.46}"
GOOZE_PKG="${GOOZE_PKG:-gooze.dev/pkg/gooze@v1.8.0}"
GO_MUTESTING_PKG="${GO_MUTESTING_PKG:-github.com/avito-tech/go-mutesting/cmd/go-mutesting@v0.0.0-20261002081621-9ce5f731e321}"
GOMU_PKG="${GOMU_PKG:-github.com/sivchari/gomu/cmd/gomu@v0.3.0}"
TURANGO_PKG="${TURANGO_PKG:-github.com/jh125486/turango/cmd/turango@v0.0.0-20260826141654-0c9184696f89}"
OOZE_MOD="${OOZE_MOD:-github.com/gtramontina/ooze@v0.2.0}"

TOOLS=(
  "gremlins|$GREMLINS_PKG"
  "mutago|$MUTAGO_PKG"
  "gooze|$GOOZE_PKG"
  "go-mutesting|$GO_MUTESTING_PKG"
  "gomu|$GOMU_PKG"
  "turango|$TURANGO_PKG"
)

STATUS_TSV="$OUT_DIR/install-status.tsv"
: > "$STATUS_TSV"

installed_version() {
  local bin_path="$1"
  go version -m "$bin_path" 2>/dev/null | awk '$1 == "mod" { print $3; exit }'
}

install_cli() {
  local name="$1" pkg="$2"
  local want_ver="${pkg##*@}"
  local bin_path="$BIN_DIR/$name"
  local log="$LOG_DIR/${name}.log"

  if (( FORCE_INSTALL == 0 )) && [[ -x "$bin_path" ]]; then
    local got_ver
    got_ver="$(installed_version "$bin_path")"
    if [[ "$got_ver" == "$want_ver" ]]; then
      printf "Checking   %-14s (%s)... OK (cached)\n" "$name" "$want_ver"
      printf "%s\t%s\tok\t%s\n" "$name" "$pkg" "$bin_path" >> "$STATUS_TSV"
      return 0
    fi
  fi

  printf "Installing %-14s (%s)... " "$name" "$pkg"
  if env GOBIN="$BIN_DIR" go install "$pkg" >"$log" 2>&1; then
    if [[ -x "$bin_path" ]]; then
      echo "OK"
      printf "%s\t%s\tok\t%s\n" "$name" "$pkg" "$bin_path" >> "$STATUS_TSV"
    else
      echo "FAILED (binary not found at $bin_path)"
      printf "%s\t%s\tmissing_binary\t%s\n" "$name" "$pkg" "$log" >> "$STATUS_TSV"
    fi
  else
    echo "FAILED (see $log)"
    printf "%s\t%s\tbuild_failed\t%s\n" "$name" "$pkg" "$log" >> "$STATUS_TSV"
  fi
}

for spec in "${TOOLS[@]}"; do
  IFS='|' read -r name pkg <<<"$spec"
  install_cli "$name" "$pkg"
done

printf "Pre-fetching %-12s (%s + deps)... " "ooze" "$OOZE_MOD"
ooze_log="$LOG_DIR/ooze.log"
ooze_seed="$OUT_DIR/ooze-seed"
mkdir -p "$ooze_seed"
cat > "$ooze_seed/deps.go" <<'EOF'
package oozeseed

import (
	_ "github.com/gtramontina/ooze"
	_ "github.com/gtramontina/ooze/viruses/arithmetic"
	_ "github.com/gtramontina/ooze/viruses/arithmeticassignment"
	_ "github.com/gtramontina/ooze/viruses/arithmeticassignmentinvert"
	_ "github.com/gtramontina/ooze/viruses/bitwise"
	_ "github.com/gtramontina/ooze/viruses/comparison"
	_ "github.com/gtramontina/ooze/viruses/comparisoninvert"
	_ "github.com/gtramontina/ooze/viruses/comparisonreplace"
	_ "github.com/gtramontina/ooze/viruses/floatdecrement"
	_ "github.com/gtramontina/ooze/viruses/floatincrement"
	_ "github.com/gtramontina/ooze/viruses/integerdecrement"
	_ "github.com/gtramontina/ooze/viruses/integerincrement"
	_ "github.com/gtramontina/ooze/viruses/loopbreak"
	_ "github.com/gtramontina/ooze/viruses/loopcondition"
	_ "github.com/gtramontina/ooze/viruses/rangebreak"
)
EOF
if (
  cd "$ooze_seed" \
    && rm -f go.mod go.sum \
    && go mod init oozeseed \
    && go get "$OOZE_MOD" \
    && go mod tidy \
    && go mod download all
) >"$ooze_log" 2>&1; then
  echo "OK"
  printf "%s\t%s\tok\t%s\n" "ooze" "$OOZE_MOD" "$ooze_seed" >> "$STATUS_TSV"
else
  echo "FAILED (see $ooze_log)"
  printf "%s\t%s\tdownload_failed\t%s\n" "ooze" "$OOZE_MOD" "$ooze_log" >> "$STATUS_TSV"
fi

# Pre-clone pinned external benchmark repositories into benchmarks/out/repos/
# (reusing benchmarks/out/devloop/cobra-src when already present).
REPOS_DIR="$OUT_DIR/repos"
mkdir -p "$REPOS_DIR"
UUID_REF="${UUID_REF:-v1.6.0}"
COBRA_REF="${COBRA_REF:-v1.10.2}"

if [[ ! -d "$REPOS_DIR/uuid/.git" ]]; then
  printf "Cloning %-17s (%s)... " "google/uuid" "$UUID_REF"
  if git clone --depth 1 --branch "$UUID_REF" https://github.com/google/uuid.git "$REPOS_DIR/uuid" >"$LOG_DIR/clone-uuid.log" 2>&1; then
    echo "OK"
  else
    echo "FAILED (see $LOG_DIR/clone-uuid.log)"
  fi
fi

if [[ ! -d "$REPOS_DIR/cobra/.git" ]]; then
  if [[ -d "$OUT_DIR/devloop/cobra-src/.git" ]]; then
    cp -R "$OUT_DIR/devloop/cobra-src" "$REPOS_DIR/cobra"
    echo "Copied cached spf13/cobra into $REPOS_DIR/cobra"
  else
    printf "Cloning %-17s (%s)... " "spf13/cobra" "$COBRA_REF"
    if git clone --depth 1 --branch "$COBRA_REF" https://github.com/spf13/cobra.git "$REPOS_DIR/cobra" >"$LOG_DIR/clone-cobra.log" 2>&1; then
      echo "OK"
    else
      echo "FAILED (see $LOG_DIR/clone-cobra.log)"
    fi
  fi
fi

# Also pre-download external repo Go dependencies so offline benchmark runs succeed.
for repo_name in uuid cobra; do
  if [[ -f "$REPOS_DIR/$repo_name/go.mod" ]]; then
    printf "Downloading Go deps for %-10s... " "$repo_name"
    if (cd "$REPOS_DIR/$repo_name" && go mod download all) >"$LOG_DIR/deps-${repo_name}.log" 2>&1; then
      echo "OK"
    else
      echo "FAILED (see $LOG_DIR/deps-${repo_name}.log)"
    fi
  fi
done

# Emit machine-readable JSON summary alongside the TSV.
python3 - "$STATUS_TSV" "$OUT_DIR/install-status.json" <<'PY'
import json, pathlib, sys
rows = []
for line in pathlib.Path(sys.argv[1]).read_text().splitlines():
    if not line.strip():
        continue
    name, pkg, status, detail = line.split("\t", 3)
    rows.append({"tool": name, "package": pkg, "status": status, "detail": detail})
pathlib.Path(sys.argv[2]).write_text(json.dumps(rows, indent=2) + "\n")
PY

echo
echo "Install summary ($OUT_DIR/install-status.json):"
column -t -s $'\t' "$STATUS_TSV" 2>/dev/null || cat "$STATUS_TSV"
