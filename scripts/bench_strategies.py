#!/usr/bin/env python3
"""Benchmark all batching strategies under varying arrival rates.

Generates per-strategy JSON configs, runs schedsim for each (strategy, lambda)
combo, parses output, and produces CSV + summary tables.

Usage:
    python3 scripts/bench_strategies.py --binary ./schedsim
    python3 scripts/bench_strategies.py --report          # generate markdown from CSV
"""

import argparse
import csv
import json
import os
import re
import subprocess
import sys
from concurrent.futures import ProcessPoolExecutor, as_completed

# ---------------------------------------------------------------------------
# Constants
# ---------------------------------------------------------------------------

LAMBDAS = [0.005, 0.01, 0.015, 0.02, 0.03, 0.04, 0.05, 0.06, 0.07, 0.08]

STRATEGIES = {
    0:  ("NoBatch",               {"max_batch_size": 1}),
    1:  ("AlwaysBatch",           {"max_batch_size": 32}),
    2:  ("DownstreamFull",        {"max_batch_size": 32}),
    3:  ("DownstreamThreshold",   {"max_batch_size": 32, "threshold": 8}),
    4:  ("InputBacklog",          {"max_batch_size": 32, "threshold": 4}),
    5:  ("Opportunistic",         {"max_batch_size": 32}),
    6:  ("ProportionalPressure",  {"max_batch_size": 32, "alpha": 0.5}),
    7:  ("Deadline",              {"max_batch_size": 32, "max_wait": 100.0}),
    8:  ("EWMA",                  {"max_batch_size": 32, "alpha": 0.1}),
    9:  ("DrainAware",            {"max_batch_size": 32, "drain_wait": 50.0}),
    10: ("AdaptiveTimed",         {"max_batch_size": 32, "alpha": 0.1, "ds_weight": 0.5}),
}

STAGE1_BASE = {
    "batch_cost": 40.0,
    "cost_factor": 1.0,
    "cost_metric": 0,
    "in_queue_cap": 0,
}

STAGE2 = {
    "batch_cost": 0.0,
    "cost_factor": 0.5,
    "strategy": 0,
    "max_batch_size": 1,
    "in_queue_cap": 64,
    "cost_metric": 0,
}

SIM_ARGS = ["--topo=3", "--mu=0.1", "--genType=0", "--duration=10000000"]

CFG_DIR = "cfgs/bench"
RESULTS_DIR = "results"
CSV_PATH = os.path.join(RESULTS_DIR, "bench_strategies.csv")
REPORT_PATH = os.path.join("docs", "strategy_report.md")

CSV_FIELDS = [
    "strategy_id", "strategy_name", "lambda",
    "count", "stolen", "avg", "stddev",
    "p50", "p90", "p95", "p99", "throughput",
]

# ---------------------------------------------------------------------------
# Config generation
# ---------------------------------------------------------------------------

def make_config(strategy_id: int) -> dict:
    """Build a 2-stage pipeline config for the given strategy."""
    name, extra = STRATEGIES[strategy_id]
    stage1 = dict(STAGE1_BASE)
    stage1["strategy"] = strategy_id
    stage1.update(extra)
    return {"stages": [stage1, dict(STAGE2)]}


def write_configs() -> dict[int, str]:
    """Write JSON configs for all strategies; return {id: path}."""
    os.makedirs(CFG_DIR, exist_ok=True)
    paths = {}
    for sid in STRATEGIES:
        path = os.path.join(CFG_DIR, f"strategy_{sid}.json")
        with open(path, "w") as f:
            json.dump(make_config(sid), f, indent=2)
        paths[sid] = path
    return paths


# ---------------------------------------------------------------------------
# Running simulations
# ---------------------------------------------------------------------------

def parse_output(stdout: str) -> dict | None:
    """Parse schedsim tab-delimited stats line into a dict."""
    # Look for the data line after the header
    lines = stdout.strip().split("\n")
    for i, line in enumerate(lines):
        if line.startswith("Count\t"):
            if i + 1 < len(lines):
                parts = lines[i + 1].split("\t")
                if len(parts) >= 9:
                    return {
                        "count": int(parts[0]),
                        "stolen": int(parts[1]),
                        "avg": float(parts[2]),
                        "stddev": float(parts[3]),
                        "p50": float(parts[4]),
                        "p90": float(parts[5]),
                        "p95": float(parts[6]),
                        "p99": float(parts[7]),
                        "throughput": float(parts[8]),
                    }
    return None


def run_one(binary: str, cfg_path: str, lam: float, strategy_id: int) -> dict | None:
    """Run a single simulation and return parsed results."""
    cmd = [binary] + SIM_ARGS + [f"--lambda={lam}", f"--config={cfg_path}"]
    try:
        result = subprocess.run(cmd, capture_output=True, text=True, timeout=300)
        if result.returncode != 0:
            print(f"  ERROR strategy={strategy_id} lambda={lam}: {result.stderr.strip()}", file=sys.stderr)
            return None
        parsed = parse_output(result.stdout)
        if parsed is None:
            print(f"  PARSE ERROR strategy={strategy_id} lambda={lam}", file=sys.stderr)
            print(f"    stdout: {result.stdout[:200]}", file=sys.stderr)
        return parsed
    except subprocess.TimeoutExpired:
        print(f"  TIMEOUT strategy={strategy_id} lambda={lam}", file=sys.stderr)
        return None


def run_single_job(args):
    """Wrapper for ProcessPoolExecutor — unpacks tuple args."""
    binary, cfg_path, lam, sid, name = args
    result = run_one(binary, cfg_path, lam, sid)
    if result is not None:
        result["strategy_id"] = sid
        result["strategy_name"] = name
        result["lambda"] = lam
    return result


def run_all(binary: str, cfg_paths: dict[int, str], max_workers: int = 8) -> list[dict]:
    """Run all (strategy, lambda) combos in parallel."""
    jobs = []
    for sid, (name, _) in STRATEGIES.items():
        for lam in LAMBDAS:
            jobs.append((binary, cfg_paths[sid], lam, sid, name))

    total = len(jobs)
    results = []
    completed = 0

    with ProcessPoolExecutor(max_workers=max_workers) as executor:
        futures = {executor.submit(run_single_job, j): j for j in jobs}
        for future in as_completed(futures):
            completed += 1
            job = futures[future]
            sid, lam = job[3], job[2]
            r = future.result()
            if r is not None:
                results.append(r)
                print(f"  [{completed}/{total}] strategy={sid} lambda={lam:.3f} -> avg={r['avg']:.1f} p99={r['p99']:.1f}")
            else:
                print(f"  [{completed}/{total}] strategy={sid} lambda={lam:.3f} -> FAILED")

    # Sort for deterministic CSV output
    results.sort(key=lambda r: (r["strategy_id"], r["lambda"]))
    return results


def write_csv(results: list[dict]):
    """Write results to CSV."""
    os.makedirs(RESULTS_DIR, exist_ok=True)
    with open(CSV_PATH, "w", newline="") as f:
        writer = csv.DictWriter(f, fieldnames=CSV_FIELDS)
        writer.writeheader()
        writer.writerows(results)
    print(f"\nWrote {len(results)} rows to {CSV_PATH}")


# ---------------------------------------------------------------------------
# Summary tables
# ---------------------------------------------------------------------------

def load_csv() -> list[dict]:
    """Load results from CSV."""
    with open(CSV_PATH) as f:
        reader = csv.DictReader(f)
        rows = []
        for row in reader:
            row["strategy_id"] = int(row["strategy_id"])
            row["lambda"] = float(row["lambda"])
            for k in ("count", "stolen"):
                row[k] = int(float(row[k]))
            for k in ("avg", "stddev", "p50", "p90", "p95", "p99", "throughput"):
                row[k] = float(row[k])
            rows.append(row)
    return rows


def build_matrix(results: list[dict], metric: str) -> tuple[list[str], list[float], dict]:
    """Build a strategy x lambda matrix for a given metric.

    Returns (strategy_names, lambdas, matrix) where matrix[name][lam] = value.
    """
    names = []
    seen = set()
    for r in results:
        key = (r["strategy_id"], r["strategy_name"])
        if key not in seen:
            seen.add(key)
            names.append(r["strategy_name"])

    lams = sorted(set(r["lambda"] for r in results))

    matrix = {}
    for r in results:
        name = r["strategy_name"]
        if name not in matrix:
            matrix[name] = {}
        matrix[name][r["lambda"]] = r[metric]

    return names, lams, matrix


def format_table(names, lams, matrix, fmt=".1f"):
    """Format a strategy x lambda matrix as an aligned text table."""
    # Header
    header = f"{'Strategy':<24s}" + "".join(f"{lam:>10.3f}" for lam in lams)
    sep = "-" * len(header)
    lines = [header, sep]
    for name in names:
        row = f"{name:<24s}"
        for lam in lams:
            val = matrix.get(name, {}).get(lam)
            if val is not None:
                row += f"{val:>10{fmt}}"
            else:
                row += f"{'N/A':>10s}"
        lines.append(row)
    return "\n".join(lines)


def format_md_table(names, lams, matrix, fmt=".1f"):
    """Format a strategy x lambda matrix as a Markdown table."""
    header = "| Strategy |" + "|".join(f" {lam:.3f} " for lam in lams) + "|"
    sep = "|----------|" + "|".join("--------:" for _ in lams) + "|"
    lines = [header, sep]
    for name in names:
        row = f"| {name} |"
        for lam in lams:
            val = matrix.get(name, {}).get(lam)
            if val is not None:
                row += f" {val:{fmt}} |"
            else:
                row += " N/A |"
        lines.append(row)
    return "\n".join(lines)


def print_summary(results: list[dict]):
    """Print summary tables to stdout."""
    print("\n" + "=" * 80)
    print("AVG LATENCY (μs) — Strategy × Lambda")
    print("=" * 80)
    names, lams, matrix = build_matrix(results, "avg")
    print(format_table(names, lams, matrix))

    print("\n" + "=" * 80)
    print("P99 LATENCY (μs) — Strategy × Lambda")
    print("=" * 80)
    names, lams, matrix = build_matrix(results, "p99")
    print(format_table(names, lams, matrix))

    print("\n" + "=" * 80)
    print("THROUGHPUT (reqs/μs) — Strategy × Lambda")
    print("=" * 80)
    names, lams, matrix = build_matrix(results, "throughput")
    print(format_table(names, lams, matrix, fmt=".6f"))


# ---------------------------------------------------------------------------
# Report generation
# ---------------------------------------------------------------------------

def generate_report(results: list[dict]):
    """Generate docs/strategy_report.md from results."""
    os.makedirs("docs", exist_ok=True)

    names, lams, avg_matrix = build_matrix(results, "avg")
    _, _, p99_matrix = build_matrix(results, "p99")
    _, _, tp_matrix = build_matrix(results, "throughput")
    _, _, p50_matrix = build_matrix(results, "p50")

    # Categorize lambdas
    low_lams = [l for l in lams if l <= 0.015]
    med_lams = [l for l in lams if 0.02 <= l <= 0.04]
    high_lams = [l for l in lams if l >= 0.05]

    def best_at(matrix, lam, lower_is_better=True):
        """Find the best strategy at a given lambda."""
        best_name, best_val = None, None
        for name in names:
            val = matrix.get(name, {}).get(lam)
            if val is None:
                continue
            if best_val is None or (lower_is_better and val < best_val) or (not lower_is_better and val > best_val):
                best_name, best_val = name, val
        return best_name, best_val

    # Build analysis sections
    low_analysis = []
    if low_lams:
        low_analysis.append("At low load (lambda <= 0.015), all strategies operate well below the no-batch capacity ceiling (0.02 reqs/us):\n")
        for lam in low_lams:
            best, val = best_at(avg_matrix, lam)
            worst, wval = best_at(avg_matrix, lam, lower_is_better=False)
            low_analysis.append(f"- **lambda={lam}**: Best avg latency: {best} ({val:.1f} us), Worst: {worst} ({wval:.1f} us)")

    med_analysis = []
    if med_lams:
        med_analysis.append("At medium load (0.02 <= lambda <= 0.04), non-batching strategies begin to saturate:\n")
        for lam in med_lams:
            best, val = best_at(avg_matrix, lam)
            nobatch_val = avg_matrix.get("NoBatch", {}).get(lam)
            note = ""
            if nobatch_val is not None and nobatch_val > 1000:
                note = f" (NoBatch saturated: {nobatch_val:.0f} us)"
            med_analysis.append(f"- **lambda={lam}**: Best avg latency: {best} ({val:.1f} us){note}")

    high_analysis = []
    if high_lams:
        high_analysis.append("At high load (lambda >= 0.05), only effective batching strategies can maintain stability:\n")
        for lam in high_lams:
            best, val = best_at(avg_matrix, lam)
            best_tp, tpval = best_at(tp_matrix, lam, lower_is_better=False)
            high_analysis.append(f"- **lambda={lam}**: Best avg latency: {best} ({val:.1f} us), Best throughput: {best_tp} ({tpval:.6f} reqs/us)")

    # Key findings
    findings = []
    # Check NoBatch saturation
    nb_vals = avg_matrix.get("NoBatch", {})
    sat_lam = None
    for lam in sorted(nb_vals.keys()):
        if nb_vals[lam] > 500:
            sat_lam = lam
            break
    if sat_lam:
        findings.append(f"1. **NoBatch saturates around lambda={sat_lam}** as expected (capacity ~0.02 reqs/us with cost/req=50us).")

    # Check AlwaysBatch at low load
    ab_low = avg_matrix.get("AlwaysBatch", {}).get(lams[0]) if lams else None
    nb_low = avg_matrix.get("NoBatch", {}).get(lams[0]) if lams else None
    if ab_low and nb_low and ab_low > nb_low:
        findings.append(f"2. **AlwaysBatch has higher latency at low load** ({ab_low:.1f} us vs NoBatch {nb_low:.1f} us at lambda={lams[0]}) due to waiting for full batches when arrivals are sparse.")

    # Find crossover point
    for lam in lams:
        ab_val = avg_matrix.get("AlwaysBatch", {}).get(lam)
        nb_val = avg_matrix.get("NoBatch", {}).get(lam)
        if ab_val and nb_val and nb_val > ab_val:
            findings.append(f"3. **Batching becomes beneficial around lambda={lam}** where NoBatch avg ({nb_val:.1f} us) exceeds AlwaysBatch ({ab_val:.1f} us).")
            break

    # Best overall strategy at high load
    if high_lams:
        high_lam = high_lams[-1]
        best, val = best_at(avg_matrix, high_lam)
        findings.append(f"4. **Best strategy at highest load (lambda={high_lam})**: {best} with avg latency {val:.1f} us.")

    # Adaptive strategies comparison
    adaptive_ids = [8, 10]
    adaptive_names = [STRATEGIES[i][0] for i in adaptive_ids]
    if high_lams:
        mid_high = high_lams[len(high_lams)//2]
        vals = [(n, avg_matrix.get(n, {}).get(mid_high, float('inf'))) for n in adaptive_names]
        vals.sort(key=lambda x: x[1])
        if len(vals) >= 2:
            findings.append(f"5. **Adaptive strategies at lambda={mid_high}**: " + ", ".join(f"{n} ({v:.1f} us)" for n, v in vals) + ".")

    report = f"""# Batching Strategy Benchmark Report

## Methodology

- **Simulator**: schedsim discrete-event simulator
- **Topology**: 2-stage pipeline (`--topo=3`)
- **Arrival process**: Poisson arrivals, exponential service (`--genType=0`)
- **Service rate**: mu=0.1 (mean service time = 10 us)
- **Duration**: 10,000,000 time units per run
- **Stage 1** (variable): batch_cost=40.0, cost_factor=1.0, cost_metric=0 (service-time based)
- **Stage 2** (fixed sink): batch_cost=0.0, cost_factor=0.5, strategy=0 (NoBatch), in_queue_cap=64

### Capacity Analysis

- **No-batch** (B=1): cost/req = batch_cost + cost_factor * service_time = 40 + 1*10 = 50 us → capacity = 1/50 = 0.02 reqs/us
- **Max-batch** (B=32): cost/req = (40 + 32*10)/32 = 360/32 = 11.25 us → capacity = 1/11.25 ≈ 0.089 reqs/us

### Lambda Sweep

{', '.join(f'{l}' for l in lams)} reqs/us (25%-400% of no-batch capacity; up to ~90% of max-batch capacity)

## Strategies Tested

| ID | Name | Key Parameters |
|----|------|---------------|
| 0 | NoBatch | max_batch_size=1 |
| 1 | AlwaysBatch | max_batch_size=32 |
| 2 | DownstreamFull | max_batch_size=32 |
| 3 | DownstreamThreshold | max_batch_size=32, threshold=8 |
| 4 | InputBacklog | max_batch_size=32, threshold=4 |
| 5 | Opportunistic | max_batch_size=32 |
| 6 | ProportionalPressure | max_batch_size=32, alpha=0.5 |
| 7 | Deadline | max_batch_size=32, max_wait=100.0 |
| 8 | EWMA | max_batch_size=32, alpha=0.1 |
| 9 | DrainAware | max_batch_size=32, drain_wait=50.0 |
| 10 | AdaptiveTimed | max_batch_size=32, alpha=0.1, ds_weight=0.5 |

## Results

### Average Latency (us)

{format_md_table(names, lams, avg_matrix)}

### P50 Latency (us)

{format_md_table(names, lams, p50_matrix)}

### P99 Latency (us)

{format_md_table(names, lams, p99_matrix)}

### Throughput (reqs/us)

{format_md_table(names, lams, tp_matrix, fmt=".6f")}

## Analysis

### Low Load Behavior

{chr(10).join(low_analysis)}

### Medium Load Behavior

{chr(10).join(med_analysis)}

### High Load Behavior

{chr(10).join(high_analysis)}

## Key Findings

{chr(10).join(findings)}
"""

    with open(REPORT_PATH, "w") as f:
        f.write(report)
    print(f"Wrote report to {REPORT_PATH}")


# ---------------------------------------------------------------------------
# Main
# ---------------------------------------------------------------------------

def main():
    parser = argparse.ArgumentParser(description="Benchmark all batching strategies")
    parser.add_argument("--binary", default="./schedsim", help="Path to schedsim binary")
    parser.add_argument("--workers", type=int, default=8, help="Parallel workers")
    parser.add_argument("--report", action="store_true", help="Generate markdown report from existing CSV")
    args = parser.parse_args()

    if args.report:
        results = load_csv()
        print_summary(results)
        generate_report(results)
        return

    print(f"Binary: {args.binary}")
    print(f"Strategies: {len(STRATEGIES)}")
    print(f"Lambdas: {len(LAMBDAS)}")
    print(f"Total runs: {len(STRATEGIES) * len(LAMBDAS)}")
    print()

    # Step 1: Generate configs
    print("Generating configs...")
    cfg_paths = write_configs()
    for sid, path in sorted(cfg_paths.items()):
        print(f"  [{sid}] {STRATEGIES[sid][0]} -> {path}")

    # Step 2: Run simulations
    print(f"\nRunning {len(STRATEGIES) * len(LAMBDAS)} simulations (workers={args.workers})...")
    results = run_all(args.binary, cfg_paths, max_workers=args.workers)

    # Step 3: Write CSV
    write_csv(results)

    # Step 4: Print summary
    print_summary(results)

    # Step 5: Generate report
    generate_report(results)


if __name__ == "__main__":
    main()
