#!/usr/bin/env python3
"""Compare ethrex v34 LEVM with the timed adapter on deterministic local fixtures."""
import argparse
import hashlib
import json
import os
from pathlib import Path
from statistics import median
import subprocess

CASES = {"erc20_transfer", "dex_swap", "multicall_8", "nested8_4slots",
         "nested8_each_rw", "compute_storage_jit", "precompile_and_state"}
EMPTY_HASH = "c5d2460186f7233c927e7db2dcc703c0e500b653ca82273b7bfad8045d85a470"


def checked_parity(stock, adapter):
    if len(stock) != 27 or len(adapter) != 27:
        raise ValueError("expected 27 parity cases")
    seen = set()
    for expected, actual in zip(stock, adapter):
        tag, name, _ = expected.split(" ", 2)
        if tag != "PARITY" or name in seen or " tr=[" not in expected:
            raise ValueError(expected)
        seen.add(name)
        if expected != actual and name == "staticcall_violations":
            # Only the presence of an unmodified, absent target in the read
            # cache can differ. Still compare the entire transition and report.
            extra = f"{0x99:040x}:{{b=0,n=0,ch={EMPTY_HASH},st=Unmodified,ex=false,s=[]}}"
            before, entries = actual.split(" db=[", 1)
            cache, after = entries.split("] tr=[", 1)
            rows = cache.split(";")
            if rows.count(extra) == 1:
                rows.remove(extra)
                actual = before + " db=[" + ";".join(rows) + "] tr=[" + after
        if expected != actual:
            raise ValueError(f"parity mismatch in {name}")


def checked_journal(stock, adapter):
    expected = [f"slots_{width}_{mode}" for width in (1, 4, 7, 8, 9, 16, 31, 32, 33, 63, 64, 65, 128)
                for mode in range(6)]
    expected += [f"accounts_{width}_{mode}" for width in (1, 4, 8, 16, 32, 33, 64, 96)
                 for mode in range(3)]
    if len(stock) != len(expected) or len(adapter) != len(expected):
        raise ValueError("expected 102 journal cases")
    for name, left, right in zip(expected, stock, adapter):
        if not left.startswith(f"PARITY {name} res=") or " tr=[" not in left or left != right:
            raise ValueError(f"journal mismatch in {name}")


def checked_stats(stderr, runs, journal=False):
    lines = [line.split(" ", 1)[1] for line in stderr.splitlines() if line.startswith("GUILLOTINE_RUN ")]
    if len(lines) != 1:
        raise ValueError("expected one engine receipt")
    stats = json.loads(lines[0])
    expected = (35 * runs, 33 * runs, 0) if runs else (55, 49, 17)
    if journal:
        expected = (1734, 492, 480)
    counts = (stats["frames"], stats["published"], stats["discarded"])
    if (counts != expected or stats["native"] + stats["interpreted"] != stats["frames"]
            or any(stats[k] for k in ("compile_failures", "failures", "unhashed", "contention"))):
        raise ValueError(f"incorrect frame or writeback counts: {stats}")
    return stats


def parse_bench(lines):
    results = {}
    for line in lines:
        tag, name, elapsed, gas, refund, logs, value, output = line.split(" ", 7)
        if tag != "BENCH" or name in results or int(elapsed) <= 0:
            raise ValueError(line)
        results[name] = int(elapsed), (gas, refund, logs, value, output)
    if set(results) != CASES:
        raise ValueError(f"unexpected cases: {sorted(results)}")
    return results


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("build", type=Path)
    parser.add_argument("library", type=Path)
    parser.add_argument("out", type=Path)
    parser.add_argument("--rounds", default=6, type=int)
    parser.add_argument("--runs", default=10000, type=int)
    args = parser.parse_args()
    if args.runs <= 0 or args.rounds <= 0 or args.rounds % 2:
        parser.error("use positive runs and a positive even number of rounds")
    binaries = {mode: (args.build / (mode + "-bench")).resolve(strict=True) for mode in ("stock", "adapter")}
    library = args.library.resolve(strict=True)

    def hashes():
        return {k: hashlib.sha256(p.read_bytes()).hexdigest() for k, p in dict(binaries, library=library).items()}

    inputs = hashes()
    args.out.mkdir()
    (args.out / "inputs.json").write_text(json.dumps(dict(sha256=inputs, runs=args.runs, rounds=args.rounds)))

    def run(mode, label, runs=0):
        env = dict(os.environ, GUILLOTINE_EVMC=str(library),
                   BENCH_MODE="stock" if mode == "stock" else "guillotine")
        env.pop("GUILLOTINE_NO_KECCAK_CACHE", None)
        flags = ["bench", str(runs)] if runs else [label]
        result = subprocess.run([binaries[mode], *flags], env=env, capture_output=True, text=True, timeout=600)
        path = args.out / f"{label}-{mode}"
        path.with_suffix(".txt").write_text(result.stdout)
        path.with_suffix(".log").write_text(result.stderr)
        result.check_returncode()
        if mode == "adapter":
            checked_stats(result.stderr, runs, journal=label == "journal")
        elif "GUILLOTINE_RUN " in result.stderr:
            raise ValueError("unexpected engine receipt in pristine stock run")
        return result.stdout.splitlines()

    checked_parity(run("stock", "parity"), run("adapter", "parity"))
    checked_journal(run("stock", "journal"), run("adapter", "journal"))
    speeds = {name: [] for name in sorted(CASES)}
    for i in range(args.rounds):
        order = list(binaries)[::(-1)**i]
        pair = {m: parse_bench(run(m, str(i), args.runs)) for m in order}
        for name in speeds:
            baseline, expected = pair["stock"][name]
            elapsed, actual = pair["adapter"][name]
            if actual != expected:
                raise ValueError(f"mismatch in {name}, pair {i}")
            speeds[name].append(baseline / elapsed)
    if hashes() != inputs:
        raise ValueError("benchmark inputs changed")
    summary = {k: dict(median_paired_speedup=median(v), wins=sum(x > 1 for x in v)) for k, v in speeds.items()}
    (args.out / "summary.json").write_text(json.dumps(summary, indent=2) + "\n")
    print(json.dumps(summary))


if __name__ == "__main__":
    main()
