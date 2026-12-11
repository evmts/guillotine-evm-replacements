#!/usr/bin/env python3
"""Summarize the shared-fixture runners from their raw sample files."""

import argparse
import csv
import json
from collections import defaultdict
from pathlib import Path
from statistics import median

ROOT = Path(__file__).resolve().parents[1]


def csv_samples(path):
    results = defaultdict(lambda: defaultdict(list))
    with path.open(newline="") as stream:
        for row in csv.DictReader(stream):
            results[row["workload"]][row["engine"]].append(float(row["ns_per_call"]))
    return results


def ethereumjs_samples(path):
    results = defaultdict(dict)
    for row in json.loads(path.read_text())["rows"]:
        results[row["workload"]][row["mode"]] = row["samples_ns_per_call"]
    return results


def summarize(client):
    unit = "ns/call"
    if client == "evmc":
        results = csv_samples(ROOT / client / "samples.csv")
        baselines = {"evmone-baseline": "evmone Baseline", "evmone-advanced": "evmone Advanced"}
        replacements = {"guillotine": "Guillotine EVMC"}
    elif client == "ethrex":
        results = csv_samples(ROOT / client / "samples.csv")
        baselines = {"levm": "LEVM"}
        replacements = {"guillotine-tier1": "Guillotine Tier 1", "guillotine-tier2": "Guillotine Tier 2"}
        unit = "ns/tx"
    else:
        results = ethereumjs_samples(ROOT / client / "samples.json")
        baselines = {"stock": "EthereumJS"}
        replacements = {"tier-1": "Guillotine Tier 1", "tier-2": "Guillotine Tier 2"}

    rows = []
    for workload, engines in results.items():
        expected = set(baselines) | set(replacements)
        if set(engines) != expected or any(len(values) != 12 for values in engines.values()):
            raise ValueError(f"{client}/{workload} needs twelve samples for each engine")
        times = {name: median(samples) for name, samples in engines.items()}
        baseline = min(baselines, key=times.__getitem__)
        replacement = min(replacements, key=times.__getitem__)
        rows.append({
            "workload": workload,
            "mode": f"warm, {replacements[replacement]}",
            "baseline_name": baselines[baseline],
            "baseline": round(times[baseline], 3),
            "guillotine": round(times[replacement], 3),
            "unit": unit,
        })
    return rows


if __name__ == "__main__":
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("client", choices=["ethereumjs", "evmc", "ethrex"])
    args = parser.parse_args()
    print(json.dumps(summarize(args.client), indent=2))
