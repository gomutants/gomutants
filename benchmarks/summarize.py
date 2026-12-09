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
import pathlib
import platform
import subprocess
import sys
from collections import defaultdict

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


def check_invariants(records: list[dict]) -> list[str]:
    warnings: list[str] = []
    for r in records:
        v = r.get("verdict")
        if r.get("status") != "ok" or not v:
            continue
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
            warnings.append(
                f"Dirty working tree after `{r['scenario']}` / `{r['tool']}`."
            )

    # Check >25% mutant-count divergence in matched scenarios vs gomutants
    by_scen = defaultdict(list)
    for r in records:
        if r.get("track") == "cold-matched" and r.get("status") == "ok":
            by_scen[r["scenario"]].append(r)
    for scen, rows in sorted(by_scen.items()):
        gom = next((x for x in rows if x["tool"] == "gomutants"), None)
        if not gom or not gom.get("verdict"):
            continue
        gom_tot = int(gom["verdict"].get("total", 0))
        if gom_tot <= 0:
            continue
        for x in rows:
            if x["tool"] == "gomutants" or not x.get("verdict"):
                continue
            xt = int(x["verdict"].get("total", 0))
            if abs(xt - gom_tot) / gom_tot > 0.25:
                warnings.append(
                    f"Matched-mode count divergence in `{scen}`: `{x['tool']}` reported {xt} mutants vs `gomutants` {gom_tot} (compare `ms / tested mutant` alongside wall clock)."
                )
    return warnings


def render_standard_table(rows: list[dict]) -> list[str]:
    rows = sorted(rows, key=lambda r: tool_rank(r["tool"]))
    gom = next((r for r in rows if r["tool"] == "gomutants" and r.get("status") == "ok"), None)
    gom_mean = gom["wall_mean"] if gom else None

    lines = [
        "| Tool | W | Wall (s) | vs gomutants | Total | Killed | Lived | Not Cov | Not Viable | Timed Out | Err/Skip | Tested | ms / tested |",
        "|---|---:|---:|---:|---:|---:|---:|---:|---:|---:|---:|---:|---:|",
    ]
    for r in rows:
        v = r.get("verdict") or {}
        tot = v.get("total", 0) if r.get("status") == "ok" else "—"
        kil = v.get("killed", 0) if r.get("status") == "ok" else "—"
        liv = v.get("lived", 0) if r.get("status") == "ok" else "—"
        nc = v.get("not_covered", 0) if r.get("status") == "ok" else "—"
        nv = v.get("not_viable", 0) if r.get("status") == "ok" else "—"
        to = v.get("timed_out", 0) if r.get("status") == "ok" else "—"
        es = (v.get("error", 0) + v.get("skipped", 0)) if r.get("status") == "ok" else "—"
        tst = tested_count(v) if r.get("status") == "ok" else "—"
        name = DISPLAY_NAME.get(r["tool"], r["tool"])
        if r["tool"] == "gomutants":
            name = f"**{name}**"
        lines.append(
            f"| {name} | {r.get('effective_workers', '?')} | {fmt_wall(r)} | {fmt_speedup(gom_mean, r)} | "
            f"{tot} | {kil} | {liv} | {nc} | {nv} | {to} | {es} | {tst} | {ms_per_tested(r)} |"
        )
    return lines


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
    ]
    header = "| Tool | " + " | ".join(f"W={w} (s)" for w in worker_levels) + f" | Speedup (W=1 → W={worker_levels[-1]}) | Efficiency |"
    sep = "|---|" + "---:|" * (len(worker_levels) + 2)
    lines.extend([header, sep])

    for tool in sorted(by_tool.keys(), key=tool_rank):
        tmap = by_tool[tool]
        cells = []
        for w in worker_levels:
            rec = tmap.get(w)
            if not rec:
                cells.append("—")
            else:
                cells.append(fmt_wall(rec))
        r1 = tmap.get(1)
        rn = tmap.get(worker_levels[-1])
        if r1 and rn and r1.get("status") == "ok" and rn.get("status") == "ok" and rn["wall_mean"] > 0:
            sp = r1["wall_mean"] / rn["wall_mean"]
            eff = 100.0 * sp / worker_levels[-1]
            sp_s = f"{sp:.2f}×"
            eff_s = f"{eff:.0f}%"
        elif tool == "go-mutesting":
            sp_s = "1.00× (seq)"
            eff_s = "n/a"
        else:
            sp_s = "—"
            eff_s = "—"
        name = f"**{DISPLAY_NAME.get(tool, tool)}**" if tool == "gomutants" else DISPLAY_NAME.get(tool, tool)
        lines.append("| " + name + " | " + " | ".join(cells) + f" | {sp_s} | {eff_s} |")
    lines.append("")
    return lines


def render_resources_section(res_rows: list[dict], cliff_rows: list[dict], default_small_rows: list[dict]) -> list[str]:
    lines: list[str] = []
    if res_rows:
        lines.extend([
            "## Track E: Resource Footprint & Timeout Reliability",
            "",
            "### E1 — Peak Memory & CPU Utilization (`./internal/mutator`)",
            "",
            "Measured in a dedicated `/usr/bin/time` pass (isolated from Hyperfine).",
            "",
            "| Tool | W | Wall (s) | User CPU (s) | Sys CPU (s) | Peak RSS (MiB) | Clean Tree |",
            "|---|---:|---:|---:|---:|---:|:---:|",
        ])
        for r in sorted(res_rows, key=lambda x: tool_rank(x["tool"])):
            name = f"**{DISPLAY_NAME.get(r['tool'], r['tool'])}**" if r["tool"] == "gomutants" else DISPLAY_NAME.get(r["tool"], r["tool"])
            w = f"{r['wall_mean']:.2f}" if r.get("wall_mean") is not None else "—"
            u = f"{r['user_sec']:.2f}" if r.get("user_sec") is not None else "—"
            s = f"{r['sys_sec']:.2f}" if r.get("sys_sec") is not None else "—"
            rss = f"{r['peak_rss_mib']:.1f}" if r.get("peak_rss_mib") is not None else "—"
            clean = "yes" if r.get("clean_tree", True) else "**NO**"
            lines.append(f"| {name} | {r.get('effective_workers', '?')} | {w} | {u} | {s} | {rss} | {clean} |")
        lines.append("")

    if cliff_rows:
        by_tool_relaxed = {r["tool"]: r for r in default_small_rows if r.get("status") == "ok"}
        lines.extend([
            "### E2 — Timeout Sensitivity Under Contention (`./testdata/simple`, Default Timeout vs. Relaxed `coef=15`)",
            "",
            "| Tool | Default Timeout: Wall (s) | Default Timeout: Timed Out / Total | Relaxed (`coef=15`): Timed Out / Total |",
            "|---|---:|---:|---:|",
        ])
        for r in sorted(cliff_rows, key=lambda x: tool_rank(x["tool"])):
            name = f"**{DISPLAY_NAME.get(r['tool'], r['tool'])}**" if r["tool"] == "gomutants" else DISPLAY_NAME.get(r["tool"], r["tool"])
            v = r.get("verdict") or {}
            def_to = f"{v.get('timed_out', 0)} / {v.get('total', 0)}" if r.get("status") == "ok" else r.get("status", "—")
            rel = by_tool_relaxed.get(r["tool"])
            if rel and rel.get("verdict"):
                rv = rel["verdict"]
                rel_to = f"{rv.get('timed_out', 0)} / {rv.get('total', 0)}"
            else:
                rel_to = "—"
            lines.append(f"| {name} | {fmt_wall(r)} | {def_to} | {rel_to} |")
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
        title = "`./internal/mutator`" if target == "mutator" else "`spf13/cobra v1.10.2`"
        lines.append(f"### {title}")
        lines.append("")
        t_rows = [r for r in dev_rows if r["target"] == target]
        tools_present = sorted(
            {r["tool"] for r in t_rows} | {r["tool"] for r in cold_defaults if r["target"] == target},
            key=tool_rank,
        )
        by_pair = {(r["tool"], r["subtrack"]): r for r in t_rows}

        lines.append("| Tool | Cold Full (s) | PR Diff (s) | Warm Cache Unchanged (s) | Warm Cache 1-File Edit (s) | Single Mutant (s) |")
        lines.append("|---|---:|---:|---:|---:|---:|")
        for tool in tools_present:
            name = f"**{DISPLAY_NAME.get(tool, tool)}**" if tool == "gomutants" else DISPLAY_NAME.get(tool, tool)
            cold_r = cold_map.get((target, tool))
            cold_s = fmt_wall(cold_r) if cold_r else "—"
            cells = [cold_s]
            for st_key, _ in subtracks:
                rec = by_pair.get((tool, st_key))
                if not rec:
                    cells.append("—")
                elif rec.get("status") == "ok":
                    v = rec.get("verdict") or {}
                    tst = tested_count(v)
                    extra = f" ({tst}m)" if st_key == "pr-diff" and tst else ""
                    cells.append(f"{fmt_wall(rec)}{extra}")
                else:
                    cells.append(fmt_wall(rec))
            lines.append("| " + name + " | " + " | ".join(cells) + " |")
        lines.append("")
    return lines


def main() -> None:
    ap = argparse.ArgumentParser()
    ap.add_argument("--out-dir", required=True)
    ap.add_argument("--results-md", required=True)
    args = ap.parse_args()

    out_dir = pathlib.Path(args.out_dir)
    results_md = pathlib.Path(args.results_md)

    preflight = None
    pf_path = out_dir / "preflight.json"
    if pf_path.exists():
        preflight = json.loads(pf_path.read_text())

    records: list[dict] = []
    for sub in ("runs", "devloop-compare"):
        d = out_dir / sub
        if not d.exists():
            continue
        for p in sorted(d.glob("*.record.json")):
            records.append(json.loads(p.read_text()))

    # Export machine-readable JSON & CSV next to results.md (and inside out-dir)
    export_json = out_dir / "results.json"
    export_csv = out_dir / "results.csv"
    export_json.write_text(json.dumps({"preflight": preflight, "records": records}, indent=2) + "\n")

    csv_fields = [
        "track", "scenario", "target", "mode", "tool", "version",
        "requested_workers", "effective_workers", "status",
        "wall_mean", "wall_stddev", "wall_median", "runs",
        "total", "killed", "lived", "not_covered", "not_viable", "timed_out", "error", "skipped",
        "tested", "ms_per_tested", "peak_rss_mib", "user_sec", "sys_sec",
    ]
    with export_csv.open("w", newline="") as fh:
        w = csv.DictWriter(fh, fieldnames=csv_fields)
        w.writeheader()
        for r in records:
            v = r.get("verdict") or {}
            tst = tested_count(v)
            ms_t = round((r["wall_mean"] * 1000.0) / tst, 2) if (r.get("status") == "ok" and r.get("wall_mean") and tst > 0) else ""
            w.writerow({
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
            })

    # Collect latest known tool versions across preflight + records
    versions: dict[str, str] = {}
    if preflight:
        for t in preflight.get("tools", []):
            if t.get("version"):
                versions[t["tool"]] = t["version"]
    for r in records:
        if r.get("version"):
            versions[r["tool"]] = r["version"]

    lines: list[str] = [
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

    # Track A: Cold Matched
    track_a = [r for r in records if r.get("track") == "cold-matched"]
    if track_a:
        lines.extend([
            "## Track A: Cold Full Run — Matched Operators (Engine Throughput)",
            "",
            "Persistent caches are disabled for all tools. Each tool runs in its strongest native execution mode (`gomutants` default per-test routing, `Gremlins --test-selection`, `Mutago --coverage --per-test`, `Gooze --go-cache shared`, `Ooze ooze.Parallel()`, `turango -mutatescope=impact`).",
            "",
        ])
        scen_order = [
            "small-matched4", "mutator-matched4", "uuid-matched4",
            "small-matched-core", "mutator-matched-core", "uuid-matched-core",
            "uuid-ooze14",
        ]
        by_scen = defaultdict(list)
        for r in track_a:
            by_scen[r["scenario"]].append(r)
        for scen in scen_order + [s for s in sorted(by_scen) if s not in scen_order]:
            if scen not in by_scen:
                continue
            lines.append(f"### {SCENARIO_TITLES.get(scen, scen)}")
            lines.append("")
            lines.extend(render_standard_table(by_scen[scen]))
            lines.append("")

    # Track B: Cold Defaults
    track_b = [r for r in records if r.get("track") == "cold-defaults"]
    if track_b:
        lines.extend([
            "## Track B: Cold Full Run — Default Catalogs (Out-of-the-Box Wait)",
            "",
            "Default mutator catalogs intentionally generate different mutant counts. Read wall-clock time alongside `Tested` and `ms / tested`.",
            "",
        ])
        scen_order = ["small-defaults", "mutator-defaults", "uuid-defaults", "multipkg-defaults", "cobra-defaults"]
        by_scen = defaultdict(list)
        for r in track_b:
            by_scen[r["scenario"]].append(r)
        for scen in scen_order + [s for s in sorted(by_scen) if s not in scen_order]:
            if scen not in by_scen:
                continue
            lines.append(f"### {SCENARIO_TITLES.get(scen, scen)}")
            lines.append("")
            lines.extend(render_standard_table(by_scen[scen]))
            lines.append("")

    # Track C: Dev-Loop
    track_c = [r for r in records if r.get("track") == "devloop"]
    lines.extend(render_devloop_section(track_c, track_b))

    # Track D: Scaling
    track_d = [r for r in records if r.get("track") == "scaling"]
    lines.extend(render_scaling_section(track_d))

    # Track E: Resources & Timeout Cliff
    track_e_res = [r for r in records if r.get("track") == "resources"]
    track_e_cliff = [r for r in records if r.get("track") == "timeout-cliff"]
    small_def = [r for r in track_b if r.get("scenario") == "small-defaults"]
    lines.extend(render_resources_section(track_e_res, track_e_cliff, small_def))

    # Automated sanity warnings
    warnings = check_invariants(records)
    if warnings:
        lines.extend(["## Automated Audit Notes", ""])
        for w_msg in warnings:
            lines.append(f"- {w_msg}")
        lines.append("")

    lines.extend([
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
    ])

    results_md.write_text("\n".join(lines))
    print(f"Wrote {results_md} ({len(records)} records), {export_json}, and {export_csv}")


if __name__ == "__main__":
    main()
