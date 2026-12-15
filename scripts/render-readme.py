#!/usr/bin/env python3
"""Build the repository index from per-client benchmark summaries."""

import csv
from itertools import permutations
import json
import math
from pathlib import Path
from statistics import median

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


ETHREX_RESULTS = Path("ethrex/stateful/results/m3-20261215")
ETHREX_CASES = {
    "core": {"return", "large", "write", "revert", "nested", "deep", "caught"},
    "extra": {"erc20_transfer", "dex_swap", "multicall_8", "nested8_4slots",
              "nested8_each_rw", "compute_storage_jit", "precompile_and_state"},
}


def ethrex_results(directory):
    """Keep stateful synthetic measurements separate from upstream timings."""
    samples = {}
    orders = list(permutations(("stock", "before", "after")))
    with (directory / "samples.csv").open(newline="") as stream:
        for row in csv.DictReader(stream):
            suite, name, i = row["suite"], row["workload"], int(row["round"])
            key = (suite, name, i)
            times = tuple(float(row[k]) for k in ("stock_ns", "before_ns", "after_ns"))
            if (row["client"] != "ethrex" or name not in ETHREX_CASES.get(suite, ())
                    or key in samples or not 0 <= i < 12 or row["transactions"] != "10000"
                    or tuple(row["order"].split()) != orders[min(i, 11 - i)]
                    or not all(math.isfinite(t) and t > 0 for t in times)):
                raise ValueError(f"invalid ethrex sample {key}")
            samples[key] = times
    if len(samples) != 168:
        raise ValueError("expected twelve rounds of fourteen ethrex workloads")

    expected = {(suite, i, arm): counts
                for suite, counts in (("core", (230000, 30000, 20000)), ("extra", (350000, 330000, 0)))
                for i in range(12) for arm in ("before", "after")}
    for arm in ("before", "after"):
        expected["extra", "parity", arm] = (55, 49, 17)
        expected["extra", "journal", arm] = (1734, 492, 480)
    for line in (directory / "receipts.jsonl").read_text().splitlines():
        record = json.loads(line)
        key = (record["suite"], record["round"], record["arm"])
        counts = tuple(record[k] for k in ("frames", "published", "discarded"))
        if (counts != expected.pop(key, None)
                or record["native"] + record["interpreted"] != record["frames"]
                or min(record["native"], record["interpreted"]) < 0
                or any(record[k] for k in ("failures", "compile_failures", "contention", "unhashed"))):
            raise ValueError(f"invalid ethrex engine counters {key}")
    if expected:
        raise ValueError("missing ethrex engine counters")

    lines = [
        "## Stateful ethrex transactions",
        "",
        "Stock LEVM and guillotine-ethrex ran the same synthetic transactions on ethrex v34.0.0 "
        "on an Apple M3 Max. Each sample covers 10,000 transactions. These timings exclude node I/O "
        "and consensus. [Method and samples](" + ETHREX_RESULTS.as_posix() + "/README.md)",
        "",
        "Times are medians in ns/transaction. Speedup is the median of the twelve paired ratios.",
        "",
        "| Workload | Stock LEVM | guillotine-ethrex | Speedup | Pairs won |",
        "| --- | ---: | ---: | ---: | ---: |",
    ]
    for suite, names in ETHREX_CASES.items():
        for name in sorted(names):
            stock, _, after = zip(*(samples[suite, name, i] for i in range(12)))
            ratios = [x / y for x, y in zip(stock, after)]
            wins = sum(r > 1 for r in ratios)
            lines.append(f"| {name} | {median(stock):,.1f} | {median(after):,.1f} | "
                         f"{median(ratios):.2f}× | {wins}/12 |")
    return lines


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
    lines.extend(["", *ethrex_results(ROOT / ETHREX_RESULTS)])
    forks = json.loads((ROOT / "forks.json").read_text())
    links = [
        f"[{name} fork]({forks[directory]['repository'].removesuffix('.git')}/tree/{forks[directory]['commit']})"
        for name, directory in CLIENTS if directory in forks
    ]
    lines.extend(["", " · ".join(links), ""])
    return "\n".join(lines)


if __name__ == "__main__":
    print(render(), end="")
