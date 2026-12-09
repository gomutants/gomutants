#!/usr/bin/env python3
"""Unified benchmark summarizer for gomutants vs. Go mutation-testing competitors.

Reads:
  - <out-dir>/preflight.json
  - <out-dir>/runs/*.record.json
  - <out-dir>/devloop-compare/*.record.json

Writes:
  - <results-md>            (Markdown comparison tables + invariants + caveats)
  - <results-md stem>.json  (machine-readable dataset)
  - <results-md stem>.csv   (flat CSV for plotting / spreadsheets)
"""

from __future__ import annotations

import argparse
import csv
import datetime
import json
import os
import pathlib
import platform
import subprocess
from collections import defaultdict

REPO_ROOT = os.path.realpath(os.path.dirname(os.path.dirname(os.path.abspath(__file__))))
REPO_ROOT_PATH = pathlib.Path(REPO_ROOT)

CSV_FIELDS = [
    "track", "scenario", "target", "mode", "tool", "version",
    "requested_workers", "effective_workers", "status",
    "wall_mean", "wall_stddev", "wall_median", "runs",
    "total", "killed", "lived", "not_covered", "not_viable", "timed_out", "error", "skipped",
    "tested", "ms_per_tested", "peak_rss_mib", "user_sec", "sys_sec",
]

TRACK_A_SCENARIOS = [
    "small-matched4", "mutator-matched4", "uuid-matched4",
    "small-matched-core", "mutator-matched-core", "uuid-matched-core",
    "uuid-ooze14",
]

TRACK_B_SCENARIOS = [
    "small-defaults", "mutator-defaults", "uuid-defaults", "multipkg-defaults", "cobra-defaults",
]

METHODOLOGY_LINES = [
    "## Methodology & Caveats",
    "",
    "- **Isolated fixtures:** Every tool executes inside its own fresh temporary git-initialized copy of the target so in-place mutators (`go-mutesting`) and injected test files (`ooze`) never touch the repository or bias other tools.",
    "- **Strongest native modes:** Every tool is given its fastest documented execution flags (`Gremlins --test-selection --map-workers`, `Mutago --coverage --per-test`, `Gooze --go-cache shared`, `Ooze ooze.Parallel()`, `turango -mutatescope=impact`).",
    "- **Sequential vs. parallel:** `avito-tech/go-mutesting` has no native `--workers` flag and always runs at `W=1`; compare its single-threaded efficiency directly against Track D `W=1`.",
    "- **Matched-core granularity:** `gomutants`, `Gremlins`, `Mutago`, and `Ooze` map 1:1 on arithmetic + comparison operators; `Gooze --mutagens arithmetic,comparison` emits all 5 comparison replacements per site; `turango` bundles logical `&&`/`||` inside `operator/binary`; `go-mutesting`'s `expression/comparison` covers boundary swaps only; `gomu v0.3.0` has no CLI mutator filter flag and runs its default 18-mutator set only.",
    "- **Normalized throughput:** `ms / tested` divides wall-clock milliseconds by `KILLED + LIVED` only, excluding uncovered, non-viable, timed-out, errored, and skipped mutants.",
    "- **Mutago default file filtering:** `Mutago v2.10.46` defaults to `skip_without_test: true`, which skips production files lacking an exact `<name>_test.go` companion (visible in Track B on `mutator-defaults` and `uuid-defaults`). Matched, scaling, and dev-loop tracks pass `skip_without_test: false` so every tool mutates the same source files.",
    "- **Large-target cap & cobra failures:** Invocations exceeding `MAX_RUN_SEC` (default 900s / 15 min) are terminated cleanly and recorded as `>900s (capped)`. On `spf13/cobra`, `Ooze v0.2.0` failed offline `go.sum` verification (`stretchr/objx` under `cobra`'s `go 1.15` module rules), `gomu v0.3.0` walked all 19 files (~4,500+ mutants) and caused host OOM reboots in Track C (guarded as `skipped` by default), and `turango` exited 1 at report write.",
    "",
]

TOOL_ORDER = [
    "gomutants",
    "gremlins",
    "mutago",
    "gooze",
    "ooze",
    "go-mutesting",
    "gomu",
    "turango",
]

DISPLAY_NAME = {
    "gomutants": "gomutants",
    "gremlins": "Gremlins",
    "mutago": "Mutago",
    "gooze": "Gooze",
    "ooze": "Ooze",
    "go-mutesting": "go-mutesting (Avito)",
    "gomu": "gomu",
    "turango": "turango",
}

SCENARIO_TITLES = {
    "small-matched4": "T1 Tiny (`./testdata/simple`) — Tight 4-Operator Match",
    "mutator-matched4": "T2 Medium (`./internal/mutator`) — Tight 4-Operator Match",
    "uuid-matched4": "T2b Medium (`google/uuid v1.6.0`) — Tight 4-Operator Match",
    "small-matched-core": "T1 Tiny (`./testdata/simple`) — Universal Arithmetic + Comparison Core",
    "mutator-matched-core": "T2 Medium (`./internal/mutator`) — Universal Arithmetic + Comparison Core",
    "uuid-matched-core": "T2b Medium (`google/uuid v1.6.0`) — Universal Arithmetic + Comparison Core",
    "uuid-ooze14": "T2b Medium (`google/uuid v1.6.0`) — Exact 14-Operator Ooze Parity",
    "small-defaults": "T1 Tiny (`./testdata/simple`) — Default Catalogs (Out-of-the-Box)",
    "mutator-defaults": "T2 Medium (`./internal/mutator`) — Default Catalogs (Out-of-the-Box)",
    "uuid-defaults": "T2b Medium (`google/uuid v1.6.0`) — Default Catalogs (Out-of-the-Box)",
    "multipkg-defaults": "T4 Multi-Package (`./internal/{gotest,proctree,patch,mutator}`) — Default Catalogs",
    "cobra-defaults": "T3 Large (`spf13/cobra v1.10.2`) — Default Catalogs (15m Cap)",
}


def tool_rank(name: str) -> int:
    try:
        return TOOL_ORDER.index(name)
    except ValueError:
        return len(TOOL_ORDER)


def cpu_info() -> str:
    try:
        if platform.system() == "Darwin":
            return subprocess.check_output(
                ["sysctl", "-n", "machdep.cpu.brand_string"], text=True
            ).strip()
        for line in pathlib.Path("/proc/cpuinfo").read_text().splitlines():
            if line.lower().startswith("model name"):
                return line.split(":", 1)[1].strip()
    except Exception:
        pass
    return platform.machine()


def go_version() -> str:
    try:
        out = subprocess.check_output(["go", "version"], text=True).strip()
        parts = out.split()
        return " ".join(parts[2:4]) if len(parts) >= 4 else out
    except Exception:
        return "unknown"


def fmt_wall(rec: dict) -> str:
    st = rec.get("status")
    if st == "capped":
        cap = rec.get("cap_seconds", 900)
        return f">{cap}s (capped)"
    if st == "skipped":
        return "skipped"
    if st != "ok" or rec.get("wall_mean") is None:
        return f"error ({rec.get('error_exit', '?')})"
    mean = rec["wall_mean"]
    std = rec.get("wall_stddev") or 0.0
    runs = rec.get("runs") or 1
    if runs <= 1:
        return f"{mean:.2f}"
    return f"{mean:.2f} ± {std:.2f}"


def fmt_speedup(gom_mean, other_rec) -> str:
    if gom_mean is None or gom_mean <= 0:
        return "—"
    if other_rec.get("tool") == "gomutants":
        return "1.00×"
    if other_rec.get("status") == "capped":
        cap = other_rec.get("cap_seconds", 900)
        return f">{cap / gom_mean:.1f}× slower"
    if other_rec.get("status") != "ok" or not other_rec.get("wall_mean"):
        return "—"
    other = other_rec["wall_mean"]
    if other >= gom_mean:
        return f"{other / gom_mean:.2f}× slower"
    return f"{gom_mean / other:.2f}× faster"


def tested_count(verdict: dict | None) -> int:
    if not verdict:
        return 0
    return int(verdict.get("killed", 0)) + int(verdict.get("lived", 0))


def ms_per_tested(rec: dict) -> str:
    if rec.get("status") != "ok" or rec.get("wall_mean") is None:
        return "—"
    n = tested_count(rec.get("verdict"))
    if n <= 0:
        return "n/a"
    return f"{(rec['wall_mean'] * 1000.0) / n:.0f}"


def _resolve_within_repo(raw_path: str) -> pathlib.Path:
    resolved = os.path.realpath(os.path.join(REPO_ROOT, raw_path))
    if not resolved.startswith(REPO_ROOT + os.sep):
        raise ValueError(f"Path must reside within repository root ({REPO_ROOT}): {raw_path}")
    path = pathlib.Path(resolved).resolve()
    if not path.is_relative_to(REPO_ROOT_PATH):
        raise ValueError(f"Path must reside within repository root ({REPO_ROOT}): {raw_path}")
    return path


def _display_tool(tool: str) -> str:
    name = DISPLAY_NAME.get(tool, tool)
    return f"**{name}**" if tool == "gomutants" else name


def _fmt_opt(val, spec: str) -> str:
    return format(val, spec) if val is not None else "—"


def _check_record_invariants(r: dict) -> list[str]:
    v = r.get("verdict")
    if r.get("status") != "ok" or not v:
        return []
    warnings: list[str] = []
    tot = int(v.get("total", 0))
    parts = sum(
        int(v.get(k, 0))
        for k in ("killed", "lived", "not_covered", "not_viable", "timed_out", "error", "skipped")
    )
    if tot != parts:
        warnings.append(
            f"Count invariant mismatch in `{r['scenario']}` / `{r['tool']}`: total={tot} vs sum(statuses)={parts}."
        )
    if tot > 0 and v.get("timed_out", 0) / tot > 0.05:
        pct = 100.0 * v["timed_out"] / tot
        warnings.append(
            f"High timeout rate in `{r['scenario']}` / `{r['tool']}`: {v['timed_out']}/{tot} ({pct:.1f}%)."
        )
    if r.get("clean_tree") is False:
        warnings.append(f"Dirty working tree after `{r['scenario']}` / `{r['tool']}`.")
    return warnings


def _check_scenario_divergence(scen: str, rows: list[dict]) -> list[str]:
    gom = next((x for x in rows if x["tool"] == "gomutants"), None)
    if not gom or not gom.get("verdict"):
        return []
    gom_tot = int(gom["verdict"].get("total", 0))
    if gom_tot <= 0:
        return []
    warnings: list[str] = []
    for x in rows:
        if x["tool"] == "gomutants" or not x.get("verdict"):
            continue
        xt = int(x["verdict"].get("total", 0))
        if abs(xt - gom_tot) / gom_tot > 0.25:
            warnings.append(
                f"Matched-mode count divergence in `{scen}`: `{x['tool']}` reported {xt} mutants vs `gomutants` {gom_tot} (compare `ms / tested mutant` alongside wall clock)."
            )
    return warnings


def check_invariants(records: list[dict]) -> list[str]:
    warnings: list[str] = []
    by_scen: dict[str, list[dict]] = defaultdict(list)
    for r in records:
        warnings.extend(_check_record_invariants(r))
        if r.get("track") == "cold-matched" and r.get("status") == "ok":
            by_scen[r["scenario"]].append(r)

    for scen, rows in sorted(by_scen.items()):
        warnings.extend(_check_scenario_divergence(scen, rows))
    return warnings


def _verdict_cells(r: dict) -> tuple:
    if r.get("status") != "ok":
        return ("—",) * 8
    v = r.get("verdict") or {}
    return (
        v.get("total", 0),
        v.get("killed", 0),
        v.get("lived", 0),
        v.get("not_covered", 0),
        v.get("not_viable", 0),
        v.get("timed_out", 0),
        v.get("error", 0) + v.get("skipped", 0),
        tested_count(v),
    )


def _format_standard_row(r: dict, gom_mean) -> str:
    tot, kil, liv, nc, nv, to, es, tst = _verdict_cells(r)
    name = _display_tool(r["tool"])
    return (
        f"| {name} | {r.get('effective_workers', '?')} | {fmt_wall(r)} | {fmt_speedup(gom_mean, r)} | "
        f"{tot} | {kil} | {liv} | {nc} | {nv} | {to} | {es} | {tst} | {ms_per_tested(r)} |"
    )


def render_standard_table(rows: list[dict]) -> list[str]:
    rows = sorted(rows, key=lambda r: tool_rank(r["tool"]))
    gom = next((r for r in rows if r["tool"] == "gomutants" and r.get("status") == "ok"), None)
    gom_mean = gom["wall_mean"] if gom else None

    lines = [
        "| Tool | W | Wall (s) | vs gomutants | Total | Killed | Lived | Not Cov | Not Viable | Timed Out | Err/Skip | Tested | ms / tested |",
        "|---|---:|---:|---:|---:|---:|---:|---:|---:|---:|---:|---:|---:|",
    ]
    for r in rows:
        lines.append(_format_standard_row(r, gom_mean))
    return lines


def _format_scaling_speedup(tool: str, tmap: dict[int, dict], max_workers: int) -> tuple[str, str]:
    r1 = tmap.get(1)
    rn = tmap.get(max_workers)
    if r1 and rn and r1.get("status") == "ok" and rn.get("status") == "ok" and rn["wall_mean"] > 0:
        sp = r1["wall_mean"] / rn["wall_mean"]
        eff = 100.0 * sp / max_workers
        return f"{sp:.2f}×", f"{eff:.0f}%"
    if tool == "go-mutesting":
        return "1.00× (seq)", "n/a"
    return "—", "—"


def _format_scaling_row(tool: str, tmap: dict[int, dict], worker_levels: list[int]) -> str:
    cells = [fmt_wall(tmap[w]) if w in tmap else "—" for w in worker_levels]
    sp_s, eff_s = _format_scaling_speedup(tool, tmap, worker_levels[-1])
    return "| " + _display_tool(tool) + " | " + " | ".join(cells) + f" | {sp_s} | {eff_s} |"


def render_scaling_section(rows: list[dict]) -> list[str]:
    if not rows:
        return []
    by_tool: dict[str, dict[int, dict]] = defaultdict(dict)
    worker_levels = sorted({int(r["requested_workers"]) for r in rows})
    for r in rows:
        by_tool[r["tool"]][int(r["requested_workers"])] = r

    lines = [
        "## Track D: Concurrency & Scalability (`./internal/mutator`)",
        "",
        "Each parallel tool ran its matched-core operator set (`gomu` ran its default catalog) across increasing worker counts. Sequential `go-mutesting` is shown at `W=1` for single-threaded parity.",
        "",
        "| Tool | " + " | ".join(f"W={w} (s)" for w in worker_levels) + f" | Speedup (W=1 → W={worker_levels[-1]}) | Efficiency |",
        "|---|" + "---:|" * (len(worker_levels) + 2),
    ]
    for tool in sorted(by_tool.keys(), key=tool_rank):
        lines.append(_format_scaling_row(tool, by_tool[tool], worker_levels))
    lines.append("")
    return lines


def _render_e1_resources(res_rows: list[dict]) -> list[str]:
    if not res_rows:
        return []
    lines = [
        "## Track E: Resource Footprint & Timeout Reliability",
        "",
        "### E1 — Peak Memory & CPU Utilization (`./internal/mutator`)",
        "",
        "Measured in a dedicated `/usr/bin/time` pass (isolated from Hyperfine).",
        "",
        "| Tool | W | Wall (s) | User CPU (s) | Sys CPU (s) | Peak RSS (MiB) | Clean Tree |",
        "|---|---:|---:|---:|---:|---:|:---:|",
    ]
    for r in sorted(res_rows, key=lambda x: tool_rank(x["tool"])):
        clean = "yes" if r.get("clean_tree", True) else "**NO**"
        lines.append(
            f"| {_display_tool(r['tool'])} | {r.get('effective_workers', '?')} | "
            f"{_fmt_opt(r.get('wall_mean'), '.2f')} | {_fmt_opt(r.get('user_sec'), '.2f')} | "
            f"{_fmt_opt(r.get('sys_sec'), '.2f')} | {_fmt_opt(r.get('peak_rss_mib'), '.1f')} | {clean} |"
        )
    lines.append("")
    return lines


def _format_timeout_ratio(rec: dict | None, fallback: str) -> str:
    if not rec or not rec.get("verdict"):
        return fallback
    rv = rec["verdict"]
    return f"{rv.get('timed_out', 0)} / {rv.get('total', 0)}"


def _render_e2_timeout_cliff(cliff_rows: list[dict], default_small_rows: list[dict]) -> list[str]:
    if not cliff_rows:
        return []
    by_tool_relaxed = {r["tool"]: r for r in default_small_rows if r.get("status") == "ok"}
    lines = [
        "### E2 — Timeout Sensitivity Under Contention (`./testdata/simple`, Default Timeout vs. Relaxed `coef=15`)",
        "",
        "| Tool | Default Timeout: Wall (s) | Default Timeout: Timed Out / Total | Relaxed (`coef=15`): Timed Out / Total |",
        "|---|---:|---:|---:|",
    ]
    for r in sorted(cliff_rows, key=lambda x: tool_rank(x["tool"])):
        v = r.get("verdict") or {}
        def_to = f"{v.get('timed_out', 0)} / {v.get('total', 0)}" if r.get("status") == "ok" else r.get("status", "—")
        rel_to = _format_timeout_ratio(by_tool_relaxed.get(r["tool"]), "—")
        lines.append(f"| {_display_tool(r['tool'])} | {fmt_wall(r)} | {def_to} | {rel_to} |")
    lines.append("")
    return lines


def render_resources_section(res_rows: list[dict], cliff_rows: list[dict], default_small_rows: list[dict]) -> list[str]:
    return _render_e1_resources(res_rows) + _render_e2_timeout_cliff(cliff_rows, default_small_rows)


def _format_devloop_cell(rec: dict | None, st_key: str) -> str:
    if not rec:
        return "—"
    if rec.get("status") != "ok":
        return fmt_wall(rec)
    tst = tested_count(rec.get("verdict"))
    extra = f" ({tst}m)" if st_key == "pr-diff" and tst else ""
    return f"{fmt_wall(rec)}{extra}"


def _render_devloop_target(
    target: str,
    dev_rows: list[dict],
    cold_defaults: list[dict],
    cold_map: dict[tuple[str, str], dict],
    subtracks: list[tuple[str, str]],
) -> list[str]:
    title = "`./internal/mutator`" if target == "mutator" else "`spf13/cobra v1.10.2`"
    t_rows = [r for r in dev_rows if r["target"] == target]
    tools_present = sorted(
        {r["tool"] for r in t_rows} | {r["tool"] for r in cold_defaults if r["target"] == target},
        key=tool_rank,
    )
    by_pair = {(r["tool"], r["subtrack"]): r for r in t_rows}

    lines = [
        f"### {title}",
        "",
        "| Tool | Cold Full (s) | PR Diff (s) | Warm Cache Unchanged (s) | Warm Cache 1-File Edit (s) | Single Mutant (s) |",
        "|---|---:|---:|---:|---:|---:|",
    ]
    for tool in tools_present:
        cold_r = cold_map.get((target, tool))
        cells = [fmt_wall(cold_r) if cold_r else "—"]
        cells.extend(_format_devloop_cell(by_pair.get((tool, st_key)), st_key) for st_key, _ in subtracks)
        lines.append("| " + _display_tool(tool) + " | " + " | ".join(cells) + " |")
    lines.append("")
    return lines


def render_devloop_section(dev_rows: list[dict], cold_defaults: list[dict]) -> list[str]:
    if not dev_rows:
        return []
    cold_map = {(r["target"], r["tool"]): r for r in cold_defaults}
    targets = sorted({r["target"] for r in dev_rows}, key=lambda t: (0 if t == "mutator" else 1, t))
    subtracks = [
        ("pr-diff", "PR Diff (1-line commit)"),
        ("cache-warm", "Warm Cache (unchanged)"),
        ("cache-edit1", "Warm Cache (1-file edit)"),
        ("single", "Single Mutant Verify"),
    ]
    lines = [
        "## Track C: Cross-Tool Developer-Loop Workflows",
        "",
        "Compares incremental modes directly across every tool that supports them (tools lacking a mode are marked `—`; cold full-run wall time is shown for reference).",
        "",
    ]
    for target in targets:
        lines.extend(_render_devloop_target(target, dev_rows, cold_defaults, cold_map, subtracks))
    return lines


def _load_inputs(out_dir: pathlib.Path) -> tuple[dict | None, list[dict]]:
    pf_path = out_dir / "preflight.json"
    preflight = json.loads(pf_path.read_text()) if pf_path.exists() else None

    records: list[dict] = []
    for sub in ("runs", "devloop-compare"):
        d = out_dir / sub
        if not d.exists():
            continue
        for p in sorted(d.glob("*.record.json")):
            records.append(json.loads(p.read_text()))
    return preflight, records


def _record_to_csv_row(r: dict) -> dict:
    v = r.get("verdict") or {}
    tst = tested_count(v)
    is_ok = r.get("status") == "ok" and r.get("wall_mean") and tst > 0
    ms_t = round((r["wall_mean"] * 1000.0) / tst, 2) if is_ok else ""
    return {
        "track": r.get("track"),
        "scenario": r.get("scenario"),
        "target": r.get("target"),
        "mode": r.get("mode"),
        "tool": r.get("tool"),
        "version": r.get("version"),
        "requested_workers": r.get("requested_workers"),
        "effective_workers": r.get("effective_workers"),
        "status": r.get("status"),
        "wall_mean": r.get("wall_mean"),
        "wall_stddev": r.get("wall_stddev"),
        "wall_median": r.get("wall_median"),
        "runs": r.get("runs"),
        "total": v.get("total", ""),
        "killed": v.get("killed", ""),
        "lived": v.get("lived", ""),
        "not_covered": v.get("not_covered", ""),
        "not_viable": v.get("not_viable", ""),
        "timed_out": v.get("timed_out", ""),
        "error": v.get("error", ""),
        "skipped": v.get("skipped", ""),
        "tested": tst if v else "",
        "ms_per_tested": ms_t,
        "peak_rss_mib": r.get("peak_rss_mib", ""),
        "user_sec": r.get("user_sec", ""),
        "sys_sec": r.get("sys_sec", ""),
    }


def _export_csv(export_csv: pathlib.Path, records: list[dict]) -> None:
    with export_csv.open("w", newline="") as fh:
        w = csv.DictWriter(fh, fieldnames=CSV_FIELDS)
        w.writeheader()
        for r in records:
            w.writerow(_record_to_csv_row(r))


def _collect_versions(preflight: dict | None, records: list[dict]) -> dict[str, str]:
    versions: dict[str, str] = {}
    preflight_tools = preflight.get("tools", []) if preflight else []
    for t in preflight_tools:
        if t.get("version"):
            versions[t["tool"]] = t["version"]
    for r in records:
        if r.get("version"):
            versions[r["tool"]] = r["version"]
    return versions


def _render_header(versions: dict[str, str]) -> list[str]:
    lines = [
        "# Benchmark Results: gomutants vs. Go Mutation-Testing Competitors",
        "",
        f"_Generated: {datetime.datetime.now(datetime.timezone.utc).strftime('%Y-%m-%d')}_",
        "",
        "## Environment & Pinned Versions",
        "",
        "| Component | Version / Value |",
        "|---|---|",
        f"| Host | {platform.system()} {platform.machine()} |",
        f"| CPU | {cpu_info()} |",
        f"| Go Toolchain | {go_version()} |",
    ]
    for tool in TOOL_ORDER:
        if tool in versions:
            lines.append(f"| {DISPLAY_NAME.get(tool, tool)} | `{versions[tool]}` |")
    lines.extend([
        "",
        "Raw Hyperfine JSON, normalized verdict JSONs, `/usr/bin/time` logs, `results.json`, and `results.csv` live in `benchmarks/out/` (gitignored).",
        "",
    ])
    return lines


def _render_grouped_track(title: str, intro: str, scen_order: list[str], rows: list[dict]) -> list[str]:
    if not rows:
        return []
    lines = [title, "", intro, ""]
    by_scen: dict[str, list[dict]] = defaultdict(list)
    for r in rows:
        by_scen[r["scenario"]].append(r)
    ordered = scen_order + [s for s in sorted(by_scen) if s not in scen_order]
    for scen in ordered:
        if scen not in by_scen:
            continue
        lines.append(f"### {SCENARIO_TITLES.get(scen, scen)}")
        lines.append("")
        lines.extend(render_standard_table(by_scen[scen]))
        lines.append("")
    return lines


def _render_audit_notes(records: list[dict]) -> list[str]:
    warnings = check_invariants(records)
    if not warnings:
        return []
    lines = ["## Automated Audit Notes", ""]
    lines.extend(f"- {w_msg}" for w_msg in warnings)
    lines.append("")
    return lines


def main() -> None:
    ap = argparse.ArgumentParser()
    ap.add_argument("--out-dir", required=True)
    ap.add_argument("--results-md", required=True)
    args = ap.parse_args()

    out_dir = _resolve_within_repo(args.out_dir)
    results_md = _resolve_within_repo(args.results_md)

    preflight, records = _load_inputs(out_dir)

    export_json = out_dir / "results.json"
    export_csv = out_dir / "results.csv"
    export_json.write_text(json.dumps({"preflight": preflight, "records": records}, indent=2) + "\n")
    _export_csv(export_csv, records)

    versions = _collect_versions(preflight, records)
    track_a = [r for r in records if r.get("track") == "cold-matched"]
    track_b = [r for r in records if r.get("track") == "cold-defaults"]
    track_c = [r for r in records if r.get("track") == "devloop"]
    track_d = [r for r in records if r.get("track") == "scaling"]
    track_e_res = [r for r in records if r.get("track") == "resources"]
    track_e_cliff = [r for r in records if r.get("track") == "timeout-cliff"]
    small_def = [r for r in track_b if r.get("scenario") == "small-defaults"]

    lines: list[str] = []
    lines.extend(_render_header(versions))
    lines.extend(_render_grouped_track(
        "## Track A: Cold Full Run — Matched Operators (Engine Throughput)",
        "Persistent caches are disabled for all tools. Each tool runs in its strongest native execution mode (`gomutants` default per-test routing, `Gremlins --test-selection`, `Mutago --coverage --per-test`, `Gooze --go-cache shared`, `Ooze ooze.Parallel()`, `turango -mutatescope=impact`).",
        TRACK_A_SCENARIOS,
        track_a,
    ))
    lines.extend(_render_grouped_track(
        "## Track B: Cold Full Run — Default Catalogs (Out-of-the-Box Wait)",
        "Default mutator catalogs intentionally generate different mutant counts. Read wall-clock time alongside `Tested` and `ms / tested`.",
        TRACK_B_SCENARIOS,
        track_b,
    ))
    lines.extend(render_devloop_section(track_c, track_b))
    lines.extend(render_scaling_section(track_d))
    lines.extend(render_resources_section(track_e_res, track_e_cliff, small_def))
    lines.extend(_render_audit_notes(records))
    lines.extend(METHODOLOGY_LINES)

    results_md.write_text("\n".join(lines))
    print(f"Wrote {results_md} ({len(records)} records), {export_json}, and {export_csv}")


if __name__ == "__main__":
    main()
