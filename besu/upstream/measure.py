#!/usr/bin/env python3
"""Run Besu's bench-loop.sh unchanged and report parity with paired timings."""
import argparse
from datetime import datetime, timezone
from hashlib import sha256
import json
import os
from pathlib import Path
import platform
import statistics
import subprocess


CASES = ("divadd", "divadd_unr100")
FIELDS = ("stateRoot", "output", "gasUsed", "pass", "fork")


def run(directory, engine, inherited):
    environment = dict(inherited, BESU_OFFICIAL_ENGINE=engine)
    process = subprocess.run(
        ["sh", "bench-loop.sh"], cwd=directory, env=environment, text=True,
        capture_output=True, check=True,
    )
    records = [json.loads(line) for line in process.stdout.splitlines() if line.startswith("{")]
    frames = [line for line in process.stderr.splitlines() if line.startswith("guillotine frames=")]
    if len(records) != len(CASES):
        raise RuntimeError(f"Expected one result for each Besu case: {process.stdout}\n{process.stderr}")
    expected = ["guillotine frames=11"] * len(CASES) if engine == "guillotine" else []
    if frames != expected:
        raise RuntimeError(f"Unexpected {engine} coverage: {frames}")
    return records


def main():
    parser = argparse.ArgumentParser()
    parser.add_argument("directory", type=Path)
    parser.add_argument("--verify", action="store_true")
    parser.add_argument("--pairs", type=int, default=3)
    args = parser.parse_args()
    if args.pairs < 1:
        parser.error("--pairs must be positive")

    environment = os.environ.copy()
    started_at = datetime.now(timezone.utc).isoformat()
    java = subprocess.run(
        ["java", "-version"], env=environment, text=True, capture_output=True, check=True,
    )
    cpu_model = next(
        (line.partition(":")[2].strip() for line in Path("/proc/cpuinfo").read_text().splitlines()
         if line.startswith("model name")),
        None,
    )
    results = {case: {"baseline_ns": [], "guillotine_ns": []} for case in CASES}
    orders = []
    for index in range(1 if args.verify else args.pairs):
        order = ("stock", "guillotine") if index % 2 == 0 else ("guillotine", "stock")
        orders.append(order)
        pair = {engine: run(args.directory, engine, environment) for engine in order}
        for case, baseline, replacement in zip(CASES, pair["stock"], pair["guillotine"], strict=True):
            receipt = {field: baseline[field] for field in FIELDS}
            if (not receipt["pass"] or receipt != {field: replacement[field] for field in FIELDS}):
                raise RuntimeError(f"{case} failed gas, result, fork or state parity")
            result = results[case]
            if result.get("parity", receipt) != receipt:
                raise RuntimeError(f"{case} failed repeatability")
            result["parity"] = receipt
            result["guillotine_frames_per_process"] = 11
            if not args.verify:
                result["baseline_ns"].append(baseline["timens"])
                result["guillotine_ns"].append(replacement["timens"])

    if not args.verify:
        for result in results.values():
            result["baseline_median_ns"] = statistics.median(result["baseline_ns"])
            result["guillotine_median_ns"] = statistics.median(result["guillotine_ns"])
    library = Path(environment["GUILLOTINE_EVMC_LIB"])
    print(json.dumps({
        "start_utc": started_at,
        "platform": platform.platform(),
        "cpu_model": cpu_model,
        "cpu_affinity": sorted(os.sched_getaffinity(0)),
        "java": (java.stderr or java.stdout).splitlines(),
        "sample_order": orders,
        "evmc_sha256": sha256(library.read_bytes()).hexdigest(),
        "script_sha256": sha256((args.directory / "bench-loop.sh").read_bytes()).hexdigest(),
        "results": results,
    }, indent=2))


if __name__ == "__main__":
    main()
