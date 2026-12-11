#!/usr/bin/env python3
"""Run a paired, warmed Osaka frame benchmark for a patched Go client."""

import argparse
from datetime import datetime, timezone
import hashlib
import json
import os
from pathlib import Path
import platform
import re
import statistics
import subprocess
import tempfile


CLIENTS = {
    "geth": ("./core/vm", "Geth"),
    "erigon": ("./execution/vm", "Erigon"),
}

BENCH_ROW = re.compile(
    r"^BenchmarkGuillotineFrame/([^\s]+?)\s+(\d+)\s+([\d.]+)\s+ns/op(?:\s|$)",
    re.MULTILINE,
)


def run(command, *, cwd, env):
    result = subprocess.run(command, cwd=cwd, env=env, text=True, capture_output=True)
    if result.returncode:
        raise SystemExit(
            f"{' '.join(command)} exited {result.returncode}\n{result.stdout}{result.stderr}"
        )
    return result.stdout


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("client", choices=CLIENTS)
    parser.add_argument("checkout", type=Path)
    parser.add_argument("--library", required=True, type=Path)
    parser.add_argument("--out", required=True, type=Path)
    parser.add_argument("--cpu", type=int)
    parser.add_argument("--samples", type=int, default=9)
    parser.add_argument("--benchtime", default="250ms")
    args = parser.parse_args()
    if args.samples < 3:
        parser.error("--samples must be at least 3")
    if args.cpu is not None and args.cpu < 0:
        parser.error("--cpu must be nonnegative")
    checkout = args.checkout.resolve(strict=True)
    library = args.library.resolve(strict=True)
    package, label = CLIENTS[args.client]

    env = {
        **os.environ,
        "CGO_ENABLED": "1",
        "GOMAXPROCS": "6",
        "GUILLOTINE_EVMC_LIB": str(library),
    }
    timed_env = {**env, "GOMAXPROCS": "1"}
    prefix = ["taskset", "-c", str(args.cpu)] if args.cpu is not None else []
    samples = []
    with tempfile.TemporaryDirectory(prefix=f"{args.client}-evmc-") as tmp:
        binary = str(Path(tmp) / "frame.test")
        run(["go", "test", "-p", "6", "-buildvcs=false", "-tags", "guillotinebench",
             "-c", "-o", binary, package],
            cwd=checkout, env=env)
        parity = run(prefix + [binary, "-test.run", "^TestGuillotineFrameParity$", "-test.v"],
                     cwd=checkout, env=timed_env)
        if "PASS: TestGuillotineFrameParity" not in parity:
            raise SystemExit("The parity test did not run")
        starts_at = datetime.now(timezone.utc).isoformat()
        load_before = os.getloadavg() if hasattr(os, "getloadavg") else None
        for index in range(args.samples):
            order = ("stock", "guillotine") if index % 2 == 0 else ("guillotine", "stock")
            for backend in order:
                output = run(prefix + [
                    binary, "-test.run", "^$", "-test.bench", "^BenchmarkGuillotineFrame$",
                    "-test.benchtime", args.benchtime, "-test.count", "1", "-test.cpu", "1",
                ], cwd=checkout, env={**timed_env, "EVM_BACKEND": backend})
                benchmark_rows = BENCH_ROW.findall(output)
                ns = {name: float(value) for name, _, value in benchmark_rows}
                expected = {"add-one", "add-loop-1024"}
                if args.client == "erigon":
                    expected.add("loop3-100M")
                if ns.keys() != expected or len(benchmark_rows) != len(expected):
                    raise SystemExit(f"{backend} sample {index + 1} returned wrong workloads:\n{output}")
                samples.append({
                    "pair": index + 1, "backend": backend, "ns_per_frame": ns, "stdout": output,
                })
        load_after = os.getloadavg() if hasattr(os, "getloadavg") else None
    summaries = []
    for name in samples[0]["ns_per_frame"]:
        medians = {
            backend: statistics.median(
                sample["ns_per_frame"][name] for sample in samples if sample["backend"] == backend
            ) for backend in ("stock", "guillotine")
        }
        summaries.append({
            "workload": name, "mode": "warm Osaka frame", "baseline_name": label,
            "baseline": medians["stock"], "guillotine": medians["guillotine"], "unit": "ns/call",
        })
    with library.open("rb") as native_file:
        library_sha256 = hashlib.file_digest(native_file, "sha256").hexdigest()
    report = {
        "client": args.client,
        "start_utc": starts_at,
        "platform": platform.platform(),
        "go": run(["go", "version"], cwd=checkout, env=env).strip(),
        "c_compiler": run(["cc", "--version"], cwd=checkout, env=env).splitlines()[0],
        "cpu": args.cpu,
        "library_sha256": library_sha256,
        "load_before": load_before,
        "load_after": load_after,
        "benchtime_per_sample": args.benchtime,
        "parity_stdout": parity,
        "samples": samples,
        "summary": summaries,
    }
    args.out.write_text(json.dumps(report, indent=2) + "\n")
    print(json.dumps(summaries, indent=2))


if __name__ == "__main__":
    main()
