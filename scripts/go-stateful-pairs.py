#!/usr/bin/env python3
"""Run matched synthetic Go runtime diagnostics on one prepared client binary.

Build with the stateful prepare.sh --with-tests and run verify.sh first.
From that prepared tree use go test -c -o /tmp/client.test ./core/vm/runtime
(Geth) or ./execution/vm/runtime (Erigon). Example invocation:

    python3 scripts/go-stateful-pairs.py /tmp/client.test /path/to/libguillotine_evmc.so fresh-results

Each sample is a fresh process. The existing Go benchmarks warm up before
ResetTimer. The frame counters include setup, warmup and Go calibration.
These are host integration timings, not mainnet or native JIT coverage.
"""
import argparse
import csv
import hashlib
import json
import math
import os
from pathlib import Path
import re
from statistics import median
import struct
import subprocess

TOKEN = Path(__file__).resolve().parents[1] / "go-stateful/fixtures/erc20_bytecode.hex"
WORKLOADS = ("ERC20Transfer", "Repeated16KiB", "NestedStorageD2", "NestedStorageD4",
             "NestedStorageD8", "Nested16KiBD4", "MultiInitcodeCreate")
MODES = ("stock", "guillotine")


def digest(path):
    h = hashlib.sha256()
    with path.open("rb") as src:
        for block in iter(lambda: src.read(1024 * 1024), b""):
            h.update(block)
    return h.hexdigest()


def coverage(raw, mode):
    # Native uint64 totals, three (root, nested) groups per engine.
    banks = struct.unpack("=12Q", raw)
    own, other = banks[:6], banks[6:]
    if mode not in MODES:
        raise ValueError(mode)
    if mode == "guillotine":
        own, other = other, own
    if any(other) or not own[0] or any(own[2:]):
        raise ValueError(f"unexpected {mode} frame coverage {banks}")
    return own[:2]


def timing(text, case, iterations):
    rows = [line for line in text.splitlines() if line.startswith("BenchmarkStatefulWorkloads/")]
    if len(rows) != 1:
        raise ValueError(f"{case}: expected one benchmark result")
    match = re.fullmatch(r"BenchmarkStatefulWorkloads/(\w+)-2\s+(\d+)\s+([0-9.]+) ns/op(?:\s+.*)?", rows[0])
    if not match or match[1] != case or int(match[2]) != iterations:
        raise ValueError(rows[0])
    value = float(match[3])
    if not 0 < value < math.inf:
        raise ValueError(rows[0])
    return value


def sample(args, label, mode, flags):
    cov = args.out / f"{label}-{mode}.cov"
    log = cov.with_suffix(".log")
    cov.write_bytes(bytes(96))
    env = dict(os.environ, BENCH_MODE=mode, BENCH_JIT="1", FUSION="1", GOMAXPROCS="2",
               TOKEN_INIT=str(TOKEN), GUILLOTINE_EVMC_LIB=str(args.library), COVERAGE=str(cov))
    env.pop("GUILLOTINE_NO_KECCAK_CACHE", None)
    env.pop("FINAL_RECEIPT", None)
    with log.open("xb") as out:
        subprocess.run([str(args.binary), *flags], env=env, stdout=out, stderr=subprocess.STDOUT,
                       timeout=args.timeout, check=True)
    return log.read_text(), coverage(cov.read_bytes(), mode)


def qualify(args):
    results = []
    for mode in MODES:
        text, frames = sample(args, "parity", mode, ["-test.v", "-test.run", "^TestDifferentialStateParity$"])
        records = [line for line in text.splitlines() if "parity " in line]
        if ("--- PASS: TestDifferentialStateParity" not in text or
                not all(any(key in line for line in records)
                        for key in ("direct-log-batch", "direct-warm-revert"))):
            raise ValueError(f"{mode}: missing parity tests")
        results.append((records, frames))
    if results[0] != results[1]:
        raise ValueError("differential parity output or frame counts differ")


def checked_counts(name, counts, iterations):
    root, nested = counts["stock"]
    if name not in WORKLOADS or counts["guillotine"] != counts["stock"]:
        raise ValueError(f"{name}: unmatched or unknown workload {counts}")
    # Go runs one calibration iteration, then N iterations unless N == 1.
    # Each invocation also executes the fixture setup before ResetTimer.
    runs = 1 if iterations == 1 else 2
    timed = iterations + runs - 1
    # ERC20 deploys, mints and transfers. The factory creates once and
    # verifies its deployment separately. All other workloads warm up once.
    setup = {"ERC20Transfer": 3, "MultiInitcodeCreate": 2}.get(name, 1)
    expected_root = timed + runs * setup
    if root != expected_root:
        raise ValueError(f"{name}: expected {expected_root} root frames, got {root}")
    if name.startswith("Nested"):
        expected = int(name.rsplit("D", 1)[1]) * root
    elif name == "MultiInitcodeCreate":
        expected = timed + runs
    else:
        expected = 0
    if nested != expected:
        raise ValueError(f"{name}: expected {expected} nested frames, got {nested}")
    return root, nested


def main():
    p = argparse.ArgumentParser(description=__doc__, formatter_class=argparse.RawDescriptionHelpFormatter)
    p.add_argument("binary", type=Path)
    p.add_argument("library", type=Path)
    p.add_argument("out", type=Path)
    p.add_argument("--rounds", type=int, default=6)
    p.add_argument("--iterations", type=int, default=10000)
    p.add_argument("--timeout", type=int, default=300)
    args = p.parse_args()
    if args.rounds < 2 or args.rounds % 2 or args.iterations < 1 or args.timeout < 1:
        p.error("use positive iterations and timeout, and a positive even number of rounds")
    args.binary = args.binary.resolve(strict=True)
    args.library = args.library.resolve(strict=True)
    args.out = args.out.resolve()
    args.out.mkdir()

    def inputs():
        return {str(path): digest(path) for path in (args.binary, args.library, TOKEN)}

    hashes = inputs()
    (args.out / "inputs.json").write_text(json.dumps(dict(sha256=hashes, rounds=args.rounds,
                                                           iterations=args.iterations), indent=2))
    qualify(args)
    pairs = {name: [] for name in WORKLOADS}
    with (args.out / "samples.csv").open("x", newline="") as out:
        w = csv.writer(out)
        w.writerow(["round", "workload", "first", "root", "nested", "stock_ns", "guillotine_ns", "speedup"])
        for i in range(args.rounds):
            modes = MODES if i % 2 == 0 else MODES[::-1]
            for name in WORKLOADS:
                flags = ["-test.run", "^$", "-test.bench", f"^BenchmarkStatefulWorkloads$/^{name}$",
                         "-test.benchtime", f"{args.iterations}x"]
                counts, times = {}, {}
                for mode in modes:
                    text, counts[mode] = sample(args, f"{i}-{name}", mode, flags)
                    times[mode] = timing(text, name, args.iterations)
                root, nested = checked_counts(name, counts, args.iterations)
                ratio = times["stock"] / times["guillotine"]
                pairs[name].append(ratio)
                w.writerow([i, name, modes[0], root, nested, times["stock"], times["guillotine"], ratio])
                out.flush()
    if inputs() != hashes:
        raise ValueError("inputs changed during measurement")
    summary = {name: dict(median_paired_speedup=median(v), wins=sum(x > 1 for x in v))
               for name, v in pairs.items()}
    (args.out / "summary.json").write_text(json.dumps(summary, indent=2) + "\n")
    print(json.dumps(summary))


if __name__ == "__main__":
    main()
