#!/usr/bin/env bash
# Adapter for Ooze v0.2.0 (Go-test-embedded library with ooze.Parallel()).

adapter_available() {
  [[ -f "$OUT_DIR/ooze-seed/go.mod" && -f "$OUT_DIR/ooze-seed/go.sum" ]]
}

adapter_version() {
  echo "github.com/gtramontina/ooze v0.2.0"
}

adapter_supports() {
  case "$1" in
    defaults|matched-core|ooze14|parallel) return 0 ;;
    *) return 1 ;;
  esac
}

adapter_effective_workers() {
  printf '%s\n' "$1"
}

# Inject ooze module requirements into workdir's go.mod/go.sum and write a
# build-tagged mutation_test.go inside the target package directory.
adapter_prepare() {
  local workdir="$1" pkg="$2" mode="$3"
  local seed="$OUT_DIR/ooze-seed"

  # Normalize pkg pattern (strip trailing /... for directory resolution).
  local rel_dir="${pkg%/...}"
  rel_dir="${rel_dir#./}"
  [[ -z "$rel_dir" ]] && rel_dir="."

  python3 - "$workdir" "$rel_dir" "$mode" "$seed" "$pkg" <<'PY'
import os, pathlib, re, sys

workdir = pathlib.Path(sys.argv[1]).resolve()
rel_dir = sys.argv[2]
mode = sys.argv[3]
seed = pathlib.Path(sys.argv[4]).resolve()
pkg_pattern = sys.argv[5]

# 1. Merge require blocks from ooze-seed/go.mod into workdir/go.mod (idempotent)
seed_mod = (seed / "go.mod").read_text()
seed_sum = (seed / "go.sum").read_text()

work_mod_path = workdir / "go.mod"
work_sum_path = workdir / "go.sum"
work_mod = work_mod_path.read_text()

if "github.com/gtramontina/ooze" not in work_mod:
    reqs = []
    for line in seed_mod.splitlines():
        s = line.strip()
        if s.startswith("require ") and "(" not in s:
            reqs.append(s[len("require "):])
        elif re.match(r"^[a-zA-Z0-9._/-]+\s+v[0-9]", s):
            reqs.append(s)
    # Only add modules not already present in work_mod
    to_add = [r for r in reqs if r.split()[0] not in work_mod]
    if to_add:
        block = "\nrequire (\n" + "".join(f"\t{r}\n" for r in to_add) + ")\n"
        work_mod_path.write_text(work_mod + block)

existing_sum = work_sum_path.read_text() if work_sum_path.exists() else ""
existing_lines = set(existing_sum.splitlines())
merged_lines = list(existing_sum.splitlines())
for line in seed_sum.splitlines():
    if line and line not in existing_lines:
        merged_lines.append(line)
        existing_lines.add(line)
work_sum_path.write_text("\n".join(merged_lines) + "\n")

# 2. Detect Go package name in target dir
pkg_dir = (workdir / rel_dir).resolve()
pkg_name = None
for go_file in sorted(pkg_dir.glob("*.go")):
    if go_file.name == "mutation_test.go":
        continue
    m = re.search(r"^\s*package\s+([A-Za-z0-9_]+)", go_file.read_text(), re.M)
    if m:
        name = m.group(1)
        if not name.endswith("_test"):
            pkg_name = name
            break
if not pkg_name:
    pkg_name = pkg_dir.name

rel_root = os.path.relpath(workdir, pkg_dir)
test_pkg = pkg_pattern if pkg_pattern.startswith("./") or pkg_pattern == "." else "./" + pkg_pattern
# Normalize test command to test only this package (e.g. ./internal/mutator)
clean_test_pkg = "./" + rel_dir if rel_dir != "." else "."

# Ignore files outside rel_dir so ooze only mutates the target package when the
# fixture contains multiple packages.
ignore_opt = ""
if rel_dir != ".":
    escaped = re.escape(rel_dir)
    # Go regexp lacks negative lookahead; ignore every sibling top-level dir or non-matching path
    # Actually ooze walks from RepositoryRoot; we collect sibling dirs to ignore explicitly.
    ignore_patterns = []
    for child in sorted(workdir.iterdir()):
        if child.name.startswith(".") or child.is_file():
            continue
        if rel_dir == child.name or rel_dir.startswith(child.name + "/"):
            # If nested (e.g. internal/mutator), also ignore siblings inside internal/
            parts = pathlib.Path(rel_dir).parts
            cur = workdir
            for idx, part in enumerate(parts):
                for sib in sorted(cur.iterdir()):
                    if sib.is_dir() and sib.name != part and not sib.name.startswith("."):
                        sib_rel = sib.relative_to(workdir).as_posix()
                        ignore_patterns.append("^" + re.escape(sib_rel) + "/")
                cur = cur / part
        else:
            ignore_patterns.append("^" + re.escape(child.name) + "/")
    # Also ignore root-level .go files if target is a subdir
    ignore_patterns.append(r"^[^/]+\.go$")
    if ignore_patterns:
        pattern = "(" + "|".join(sorted(set(ignore_patterns))) + ")"
        ignore_opt = f'\t\tooze.IgnoreSourceFiles(`{pattern}`),\n'

imports = ['\t"testing"', '\t"github.com/gtramontina/ooze"']
viruses_opt = ""
if mode == "matched-core":
    imports.extend([
        '\t"github.com/gtramontina/ooze/viruses/arithmetic"',
        '\t"github.com/gtramontina/ooze/viruses/comparison"',
        '\t"github.com/gtramontina/ooze/viruses/comparisoninvert"',
    ])
    viruses_opt = (
        "\t\tooze.WithViruses(\n"
        "\t\t\tarithmetic.New(),\n"
        "\t\t\tcomparison.New(),\n"
        "\t\t\tcomparisoninvert.New(),\n"
        "\t\t),\n"
    )

src = f'''//go:build mutation

package {pkg_name}_test

import (
{chr(10).join(imports)}
)

func TestMutation(t *testing.T) {{
\tooze.Release(t,
\t\tooze.Parallel(),
\t\tooze.WithMinimumThreshold(0),
\t\tooze.WithRepositoryRoot("{rel_root}"),
\t\tooze.WithTestCommand("go test -count=1 {clean_test_pkg}"),
{ignore_opt}{viruses_opt}\t)
}}
'''
(pkg_dir / "mutation_test.go").write_text(src)
PY
}

adapter_cmd() {
  local workdir="$1" pkg="$2" mode="$3" workers="$4" tcoef="$5" out_prefix="$6"
  local rel_dir="${pkg%/...}"
  rel_dir="${rel_dir#./}"
  [[ -z "$rel_dir" ]] && rel_dir="."

  # Run `go test` in local-directory mode inside the target package so stdout
  # streams without `-v` (which would enable Ooze's verbose debug logger).
  printf '(cd "%s" && go test -count=1 -timeout 30m -tags=mutation -parallel %s -run '\''^TestMutation$'\'') </dev/null >"%s.log" 2>&1' \
    "$rel_dir" "$workers" "$out_prefix"
}

adapter_parse() {
  local workdir="$1" out_prefix="$2" workers="$3" dest_json="$4"
  local ver
  ver="$(adapter_version)"
  python3 - "${out_prefix}.log" "$dest_json" "$ver" "$workers" <<'PY'
import json, pathlib, re, sys
log_path, dest_path, ver, workers = sys.argv[1], sys.argv[2], sys.argv[3], int(sys.argv[4])
text = pathlib.Path(log_path).read_text(errors="replace") if pathlib.Path(log_path).exists() else ""
# Strip ANSI escape sequences
clean = re.sub(r"\x1b\[[0-9;]*[A-Za-z]", "", text)
def grab(label):
    m = re.search(rf"{label}:\s*(\d+)", clean)
    return int(m.group(1)) if m else 0
total = grab("Total")
killed = grab("Killed")
lived = grab("Survived")
if total == 0:
    total = killed + lived
out = {
    "tool": "ooze",
    "version": ver,
    "effective_workers": workers,
    "total": total,
    "killed": killed,
    "lived": lived,
    "not_covered": 0,
    "not_viable": 0,
    "timed_out": 0,
    "error": 0,
    "skipped": max(0, total - killed - lived),
    "capped": False,
}
pathlib.Path(dest_path).write_text(json.dumps(out, indent=2) + "\n")
PY
}
