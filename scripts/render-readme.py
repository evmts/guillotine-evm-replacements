#!/usr/bin/env python3
"""Build the repository index from per-client benchmark summaries."""

import json
import math
from pathlib import Path

ROOT = Path(__file__).resolve().parents[1]
CLIENTS = (
    ("Reth", "reth"),
    ("Geth", "geth"),
    ("Nethermind", "nethermind"),
    ("EthereumJS", "ethereumjs"),
    ("Foundry", "foundry"),
    ("Besu", "besu"),
    ("Erigon", "erigon"),
    ("ethrex", "ethrex"),
    ("ZEVM", "zevm"),
    ("evmone / EVMC", "evmc"),
    ("Py-EVM", "py-evm"),
)


def display_times(baseline, guillotine, unit):
    if unit.startswith("ns/"):
        tick = min(baseline, guillotine)
        for threshold, prefix in ((1_000_000, "ms"), (1_000, "µs")):
            if tick >= threshold:
                return baseline / threshold, guillotine / threshold, prefix + unit[2:]
    return baseline, guillotine, unit


def render():
    lines = [
        "# Guillotine EVM replacements",
        "",
        "Runnable integrations and paired upstream benchmark results. [Benchmark method](METHOD.md)",
        "",
        " · ".join(f"[{name}]({directory}/README.md)" for name, directory in CLIENTS),
    ]
    results = []
    for name, directory in CLIENTS:
        path = ROOT / directory
        example = f"[{name}]({directory}/README.md)"
        if not (path / "README.md").is_file():
            raise ValueError(f"{path} needs a README")
        summary = path / "upstream-summary.json"
        if not summary.is_file():
            continue
        rows = json.loads(summary.read_text())
        if not rows:
            raise ValueError(f"{summary} contains no results")
        for row in rows:
            baseline, guillotine = row["baseline"], row["guillotine"]
            if not all(math.isfinite(value) and value > 0 for value in (baseline, guillotine)):
                raise ValueError(f"{summary} contains invalid measurements")
            values = {
                key: str(row[key]).replace("|", r"\|").replace("\n", " ")
                for key in ("workload", "mode", "unit", "baseline_name")
            }
            stock_time, replacement_time, unit = display_times(baseline, guillotine, values["unit"])
            results.append(
                f"| {example} | {values['workload']} | {values['mode']} | "
                f"{stock_time:,.2f} {unit} ({values['baseline_name']}) | "
                f"{replacement_time:,.2f} {unit} | {baseline / guillotine:.2f}× |"
            )
    if results:
        lines.extend([
            "",
            "| Client | Upstream workload | Mode | Baseline | Guillotine | Speedup |",
            "| --- | --- | --- | ---: | ---: | ---: |",
            *results,
            "",
            "Compare timings within each row.",
        ])
    forks = json.loads((ROOT / "forks.json").read_text())
    links = [
        f"[{name} fork]({forks[directory]['repository'].removesuffix('.git')}/tree/{forks[directory]['commit']})"
        for name, directory in CLIENTS if directory in forks
    ]
    lines.extend(["", " · ".join(links), ""])
    return "\n".join(lines)


if __name__ == "__main__":
    print(render(), end="")
