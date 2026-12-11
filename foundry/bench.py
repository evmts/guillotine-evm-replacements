#!/usr/bin/env python3
"""Compare one Forge binary with the Guillotine fixture adapter disabled and enabled."""

import argparse
import json
import os
from pathlib import Path
from statistics import median
import subprocess
from time import perf_counter_ns


def run(command, directory, env, native):
    start = perf_counter_ns()
    execution = subprocess.run(command, cwd=directory, env=env, capture_output=True, text=True)
    elapsed = (perf_counter_ns() - start) / 1_000_000
    if execution.returncode != 0:
        raise RuntimeError(f"Forge exited {execution.returncode}\n{execution.stdout}\n{execution.stderr}")
    observed = "guillotine: native fixture executed" in execution.stderr.splitlines()
    if observed != native:
        raise RuntimeError(f"Unexpected native execution state\n{execution.stderr}")
    report = json.loads(execution.stdout)
    test = report["test/Compute.t.sol:ComputeTest"]["test_results"]["test_compute()"]
    if test["status"] != "Success":
        raise RuntimeError(f"Fixture failed: {test}")
    return elapsed, test["kind"]["Unit"]["gas"]


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("forge", type=Path, help="Patched Forge executable")
    parser.add_argument("library", type=Path, help="Guillotine v4 shared library")
    parser.add_argument("solc", type=Path, help="Solidity 0.8.34 executable")
    parser.add_argument("--samples", type=int, default=11)
    args = parser.parse_args()
    if args.samples < 3:
        parser.error("--samples must be at least 3")

    directory = Path(__file__).resolve().parent
    baseline = os.environ.copy()
    baseline.pop("FOUNDRY_GUILLOTINE_LIB", None)
    native = baseline | {"FOUNDRY_GUILLOTINE_LIB": str(args.library.resolve(strict=True))}
    forge = str(args.forge.resolve(strict=True))
    options = ["--use", str(args.solc.resolve(strict=True)), "--offline"]
    subprocess.run([forge, "build", *options, "--quiet"], cwd=directory, env=baseline, check=True)
    command = [forge, "test", *options, "--threads", "1", "--match-test", "test_compute", "--json"]
    _, baseline_gas = run(command, directory, baseline, False)
    _, native_gas = run(command, directory, native, True)
    if baseline_gas != native_gas:
        raise RuntimeError(f"Warmup gas differs: {baseline_gas} vs {native_gas}")
    baseline_ms = []
    native_ms = []
    for index in range(args.samples):
        if index % 2:
            b, gas_b = run(command, directory, native, True)
            a, gas_a = run(command, directory, baseline, False)
        else:
            a, gas_a = run(command, directory, baseline, False)
            b, gas_b = run(command, directory, native, True)
        if gas_a != baseline_gas or gas_b != baseline_gas:
            raise RuntimeError(f"Pair {index + 1} gas differs: {gas_a}, {gas_b}, expected {baseline_gas}")
        baseline_ms.append(a)
        native_ms.append(b)
    print(json.dumps({
        "fixture_calls": 4096,
        "fixture_gas": baseline_gas,
        "baseline_ms": baseline_ms,
        "guillotine_ms": native_ms,
        "baseline_median_ms": median(baseline_ms),
        "guillotine_median_ms": median(native_ms),
    }, indent=2))


if __name__ == "__main__":
    main()
