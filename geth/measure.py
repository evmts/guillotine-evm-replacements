#!/usr/bin/env python3
"""Run paired warm runtime or frame benchmarks for a patched Go client."""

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
    "geth": ("core/vm", "Geth", "Cancun"),
    "erigon": ("execution/vm", "Erigon", "Osaka"),
}

BENCH_ROW = re.compile(
    r"^(BenchmarkGuillotineFrame|BenchmarkSimpleLoop)/([^\s]+)\s+(\d+)\s+([\d.]+)\s+ns/op(?:\s|$)",
    re.MULTILINE,
)
LOOP_PARITY = re.compile(
    r"loop-parity name=(\S+) code=([0-9a-f]+) gas=100000000 gas_left=0 output= status=out of gas\s*$",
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
    parser.add_argument("--suite", choices=("upstream", "frames"), default="frames")
    args = parser.parse_args()
    if args.samples < 3:
        parser.error("--samples must be at least 3")
    if args.cpu is not None and args.cpu < 0:
        parser.error("--cpu must be nonnegative")
    checkout = args.checkout.resolve(strict=True)
    library = args.library.resolve(strict=True)
    package, label, revision = CLIENTS[args.client]
    upstream = args.suite == "upstream"
    benchmark = "BenchmarkSimpleLoop" if upstream else "BenchmarkGuillotineFrame"
    boundary = "runtime.Call" if args.client == "geth" else "EVM.Call"
    expected = {"loop-100M", "loop2-100M"} if upstream else {"add-one", "add-loop-1024"}
    if args.client == "erigon":
        expected.add("loop3-100M")
    match = f"^{benchmark}$"
    if upstream:
        package += "/runtime"
        match += "/^(" + "|".join(sorted(expected)) + ")$"

    env = {
        **os.environ,
        "CGO_ENABLED": "1",
        "GOMAXPROCS": "6",
        "GUILLOTINE_EVMC_LIB": str(library),
    }
    timed_env = {**env, "GOMAXPROCS": "1"}
    provenance = {}
    if upstream:
        root = Path(__file__).resolve().parents[1]
        fork = json.loads((root / "forks.json").read_text())[args.client]
        commit = run(["jj", "--no-pager", "log", "--no-graph", "-r", "@-", "-T", "commit_id"],
                     cwd=checkout, env=env).strip()
        if commit != fork["commit"]:
            raise SystemExit(f"Expected {args.client} checkout at {fork['commit']}, got {commit}")
        overlay = root / args.client / "official-runtime.patch"
        run(["patch", "--dry-run", "--reverse", "--batch", "--silent", "-p1", "-i", str(overlay)],
            cwd=checkout, env=env)
        provenance = {"checkout_commit": commit, "overlay_sha256": hashlib.sha256(overlay.read_bytes()).hexdigest()}
    prefix = ["taskset", "-c", str(args.cpu)] if args.cpu is not None else []
    samples = []
    parity = None
    loop_parity = None
    with tempfile.TemporaryDirectory(prefix=f"{args.client}-evmc-") as tmp:
        binary = str(Path(tmp) / "frame.test")
        run(["go", "test", "-p", "6", "-buildvcs=false", "-tags", "guillotinebench",
             "-c", "-o", binary, "./" + package],
            cwd=checkout, env=env)
        if not upstream:
            parity = run(prefix + [binary, "-test.run", "^TestGuillotineFrameParity$", "-test.v"],
                         cwd=checkout / package, env=timed_env)
            if "PASS: TestGuillotineFrameParity" not in parity:
                raise SystemExit("The parity test did not run")
        starts_at = datetime.now(timezone.utc).isoformat()
        load_before = os.getloadavg() if hasattr(os, "getloadavg") else None
        for index in range(args.samples):
            order = ("stock", "guillotine") if index % 2 == 0 else ("guillotine", "stock")
            for backend in order:
                output = run(prefix + [
                    binary, "-test.run", "^$", "-test.v", "-test.bench", match,
                    "-test.benchtime", args.benchtime, "-test.count", "1", "-test.cpu", "1",
                ], cwd=checkout / package, env={**timed_env, "EVM_BACKEND": backend})
                benchmark_rows = [(name, count, value) for bench, name, count, value in BENCH_ROW.findall(output)
                                  if bench == benchmark]
                ns = {name: float(value) for name, _, value in benchmark_rows}
                if ns.keys() != expected or len(benchmark_rows) != len(expected) or min(ns.values()) <= 0:
                    raise SystemExit(f"{backend} sample {index + 1} returned wrong workloads:\n{output}")
                if upstream:
                    verified = set(LOOP_PARITY.findall(output))
                    if {name for name, _ in verified} != expected or len(verified) != len(expected):
                        raise SystemExit(f"{backend} sample {index + 1} failed workload parity:\n{output}")
                    if loop_parity is not None and verified != loop_parity:
                        raise SystemExit(f"{backend} sample {index + 1} changed workload bytecode:\n{output}")
                    loop_parity = verified
                samples.append({
                    "pair": index + 1, "backend": backend, "ns_per_call": ns, "stdout": output,
                })
        load_after = os.getloadavg() if hasattr(os, "getloadavg") else None
    summaries = []
    for name in samples[0]["ns_per_call"]:
        medians = {
            backend: statistics.median(
                sample["ns_per_call"][name] for sample in samples if sample["backend"] == backend
            ) for backend in ("stock", "guillotine")
        }
        summaries.append({
            "workload": name,
            "mode": f"warm upstream {boundary} ({revision})" if upstream else "warm Osaka frame",
            "baseline_name": label,
            "baseline": medians["stock"], "guillotine": medians["guillotine"], "unit": "ns/call",
        })
    with library.open("rb") as native_file:
        library_sha256 = hashlib.file_digest(native_file, "sha256").hexdigest()
    report = {
        "client": args.client,
        "suite": args.suite,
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
        "upstream_parity": [
            {"workload": name, "code": code, "gas_used": 100_000_000, "output": "", "status": "out of gas"}
            for name, code in sorted(loop_parity or ())
        ],
        "samples": samples,
        "summary": summaries,
        **provenance,
    }
    args.out.write_text(json.dumps(report, indent=2) + "\n")
    print(json.dumps(summaries, indent=2))


if __name__ == "__main__":
    main()
