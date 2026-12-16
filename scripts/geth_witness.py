#!/usr/bin/env python3
"""Offline paired correctness check for selected blocks from frozen Osaka payloads."""
import argparse
import hashlib
import json
import os
from pathlib import Path
import struct
import subprocess
import tempfile

# The earlier window is reserved for evaluation, too. Never use these
# payloads as a training corpus or treat a subset as a full EXPB run.
WINDOWS = {
    "8131bb507472c28f23aa5a814b60442a63601e2ffb171f8d7c36b0ed1804b033": 26599602,
    "cf8d81440b661edd566fa6b610bc36b8c0f3fa53b255796c65edd772d84d6e4c": 26608030,
}

PRIORS = {
    "c8cb7dcc6bd5a9a93608b5fc90bd1365a17290d93abd5d20dc89d5579e42c37d": 26599502,
    "751bb74f0b0b937715c7ee759e7253adf97ae7c8bf6e6127c1b1ab436ae504e0": 26607930,
}


def digest(path):
    h = hashlib.sha256()
    with path.open("rb") as stream:
        for chunk in iter(lambda: stream.read(1024 * 1024), b""):
            h.update(chunk)
    return h.hexdigest()


def select(path, heights, *, prior=False):
    windows = PRIORS if prior else WINDOWS
    h = hashlib.sha256()
    wanted = set(heights)
    selected = {}
    with path.open("rb") as stream:
        for index, line in enumerate(stream):
            h.update(line)
            if any(index + start in wanted for start in windows.values()):
                selected[index] = line
    pin = h.hexdigest()
    if pin not in windows:
        raise ValueError("unrecognized payload stream")
    start = windows[pin]
    if not heights or any(n - start not in selected for n in heights):
        raise ValueError("height outside the pinned window")
    return pin, {n: selected[n - start] for n in heights}


def coverage(raw, mode):
    if len(raw) != 96 or mode not in ("stock", "guillotine"):
        raise ValueError("invalid coverage file or engine")
    counts = struct.unpack("=12Q", raw)
    own, other = counts[:6], counts[6:]
    if mode == "guillotine":
        own, other = other, own
    # One sequential Osaka block has four system calls. A pure transfer
    # need not run any user bytecode. Speculative frames are not expected.
    if any(other) or any(own[2:4]) or own[4] != 4:
        raise ValueError(f"unexpected {mode} frame counters {counts}")
    return own


COUNTERS = (
    "jit_supported", "jit_enabled_total_sentinel", "keccak_cache", "threshold",
    "native", "compiled", "interpreted", "compile_failures", "unhashed", "contention",
    "enabled_total", "batched_total", "wb_frames", "misses", "hits", "stores",
    "batches", "published", "barriers", "discarded", "failures", "peak_slots",
)


def execution_stats(stats, mode, raw):
    """Reconcile the adapter's counters with a post-execution EVMC snapshot."""
    bank = coverage(raw, mode)
    if not isinstance(stats, dict) or set(stats) != {*COUNTERS, "replacement", "frames"}:
        raise ValueError("missing or malformed execution stats")
    replacement = mode == "guillotine"
    if stats["replacement"] is not replacement:
        raise ValueError("unexpected engine in execution stats")
    frames = stats["frames"]
    if (not isinstance(frames, list) or any(type(v) is not int for v in frames)
            or tuple(frames) != struct.unpack("=12Q", raw)):
        raise ValueError("execution stats disagree with coverage")
    values = {name: stats[name] for name in COUNTERS}
    if any(type(v) is not int or not 0 <= v < 2**64 for v in values.values()):
        raise ValueError("invalid execution counter")
    if not replacement:
        if any(values.values()):
            raise ValueError("unexpected EVMC activity in stock process")
        return bank, values
    if values["jit_supported"] != 1 or values["jit_enabled_total_sentinel"] != 2**64 - 1:
        raise ValueError("unexpected EVMC process profile")
    if any(values[k] for k in ("failures", "compile_failures", "unhashed", "contention")):
        raise ValueError("EVMC failure or unaccounted execution path")
    if values["native"] + values["interpreted"] != sum(bank) or values["wb_frames"] != sum(bank):
        raise ValueError("EVMC and host frame totals differ")
    return bank, values


def check_split(priors, blocks):
    if not priors or not blocks or list(priors) != sorted(priors) or max(priors) >= min(blocks):
        raise ValueError("expected chronological prior blocks before evaluation")
    seen = set()
    for stream in (priors, blocks):
        for line in stream.values():
            for tx in json.loads(line)["params"][0]["transactions"]:
                raw = bytes.fromhex(tx.removeprefix("0x"))
                if raw in seen:
                    raise ValueError("repeated transaction in replay")
                seen.add(raw)


def block_stats(snapshot, previous, mode):
    """Subtract monotonic totals. Profile fields and peak_slots stay process-wide."""
    if not isinstance(snapshot, dict) or not isinstance(snapshot.get("frames"), list):
        raise ValueError("missing frame snapshot")
    frames = snapshot["frames"]
    if len(frames) != 12 or any(type(v) is not int or not 0 <= v < 2**64 for v in frames):
        raise ValueError("invalid frame snapshot")
    delta = dict(snapshot)
    delta["frames"] = [v - u for v, u in zip(frames, previous.get("frames", [0] * 12))]
    if min(delta["frames"]) < 0:
        raise ValueError("frame counter decreased")
    for key in COUNTERS:
        value = snapshot.get(key)
        if type(value) is not int or not 0 <= value < 2**64:
            raise ValueError("invalid counter snapshot")
        if key not in ("jit_supported", "jit_enabled_total_sentinel", "keccak_cache",
                       "threshold", "enabled_total", "batched_total", "peak_slots"):
            delta[key] -= previous.get(key, 0)
    return execution_stats(delta, mode, struct.pack("=12Q", *delta["frames"]))


def verify_sequence(binary, library, inputs, tmp, *, timed=False, reverse=False):
    args, rows = [binary], []
    if timed:
        args.append("--timed")
    for height, line, witness in inputs:
        p = json.loads(line)["params"][0]
        expected = dict(number=height, hash=p["blockHash"], stateRoot=p["stateRoot"],
                        receiptsRoot=p["receiptsRoot"], gasUsed=int(p["gasUsed"], 16),
                        transactions=len(p["transactions"]))
        block, proof = tmp / f"{height}.json", tmp / f"{height}.rlp"
        block.write_bytes(line)
        proof.write_bytes(witness.read_bytes())
        args.extend([block, proof])
        rows.append(dict(expected, witness_sha256=digest(proof), frames={}, stats={}))
    modes = ("stock", "guillotine")
    for mode in reversed(modes) if reverse else modes:
        counter = tmp / (mode + ".cov")
        counter.write_bytes(bytes(96))
        env = dict(os.environ, BENCH_MODE=mode, COVERAGE=str(counter),
                   GUILLOTINE_EVMC_LIB=str(library), BENCH_JIT="1", FUSION="1",
                   GUILLOTINE_OSAKA_ONLY="1")
        result = subprocess.run(args, env=env, check=True,
                                stdout=subprocess.PIPE, timeout=120 * len(rows))
        lines = result.stdout.splitlines()
        if len(lines) != len(rows):
            raise ValueError("unexpected block count")
        previous = {}
        for row, line in zip(rows, lines):
            actual = json.loads(line)
            receipt = actual.pop("stats", None) if isinstance(actual, dict) else None
            if timed:
                elapsed = actual.pop("timing", None) if isinstance(actual, dict) else None
                if (not isinstance(elapsed, dict) or set(elapsed) != {"process_ns", "validate_ns"}
                        or any(type(v) is not int or v <= 0 for v in elapsed.values())):
                    raise ValueError(f"{row['number']} {mode} invalid timing")
                row.setdefault("timing", {})[mode] = elapsed
            target = {k: v for k, v in row.items()
                      if k not in ("witness_sha256", "frames", "stats", "timing")}
            target["replacement"] = mode == "guillotine"
            if json.dumps(actual, sort_keys=True) != json.dumps(target, sort_keys=True):
                raise ValueError(f"{row['number']} {mode} result mismatch")
            row["frames"][mode], row["stats"][mode] = block_stats(receipt, previous, mode)
            previous = receipt
        if struct.pack("=12Q", *previous["frames"]) != counter.read_bytes():
            raise ValueError("last snapshot disagrees with coverage file")
    for row in rows:
        if row["frames"]["stock"] != row["frames"]["guillotine"]:
            raise ValueError(f"{row['number']} frame counts differ: {row['frames']}")
    return rows


def verify(binary, library, line, witness, height, tmp):
    return verify_sequence(binary, library, [(height, line, witness)], tmp)[0]


def paired_replay(binary, library, inputs, tmp, pairs):
    """Run both modes in fresh processes, keeping prior timings out of each ratio."""
    if pairs < 2 or pairs % 2:
        raise ValueError("pairs must be positive and even")
    samples = []
    for i in range(pairs):
        *prior, block = verify_sequence(binary, library, inputs, tmp, timed=True, reverse=i % 2 == 1)
        # Keep all checks and per-run receipts. Only compare identical input
        # sequences, even when a witness file changes between pairs.
        identity = [(r["witness_sha256"], r["frames"]) for r in [*prior, block]]
        if i == 0:
            expected = identity
        elif identity != expected:
            raise ValueError("witness or frame counts changed between pairs")
        ns = {mode: sum(values.values()) for mode, values in block["timing"].items()}
        samples.append(dict(first="guillotine" if i % 2 else "stock", prior_blocks=prior,
                            block=block, stock_over_guillotine=ns["stock"] / ns["guillotine"]))
    return dict(number=block["number"], pairs=samples)


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    for name in ("binary", "library", "payloads", "witness_dir"):
        parser.add_argument(name, type=Path)
    parser.add_argument("height", type=int, nargs="+")
    parser.add_argument("--prior-payloads", type=Path)
    parser.add_argument("--prior-height", type=int, action="append", default=[])
    parser.add_argument("--pairs", type=int, help="time a positive even number of matched pairs per height")
    args = parser.parse_args()
    if args.pairs is not None and (args.pairs < 2 or args.pairs % 2):
        parser.error("--pairs must be positive and even")
    if bool(args.prior_payloads) != bool(args.prior_height):
        parser.error("supply both --prior-payloads and --prior-height")
    if len(set(args.prior_height)) != len(args.prior_height):
        parser.error("duplicate prior height")
    if len(set(args.height)) != len(args.height):
        parser.error("duplicate height")
    binary, library = args.binary.resolve(), args.library.resolve()
    pins = (digest(binary), digest(library))
    pin, blocks = select(args.payloads, args.height)
    priors, metadata = {}, {}
    if args.prior_height:
        prior_pin, priors = select(args.prior_payloads, args.prior_height, prior=True)
        if PRIORS[prior_pin] + 100 != WINDOWS[pin]:
            parser.error("prior stream does not precede this evaluation window")
        check_split(priors, blocks)
        metadata["prior_sha256"] = prior_pin
    results = []
    with tempfile.TemporaryDirectory() as folder:
        for height, line in blocks.items():
            inputs = [(n, data, args.witness_dir / f"{n}.rlp")
                      for n, data in [*priors.items(), (height, line)]]
            if args.pairs is not None:
                results.append(paired_replay(binary, library, inputs, Path(folder), args.pairs))
                continue
            *warm, scored = verify_sequence(binary, library, inputs, Path(folder))
            if warm:
                scored["prior_blocks"] = warm
            results.append(scored)
    if pins != (digest(binary), digest(library)):
        raise ValueError("binary or library changed during replay")
    print(json.dumps(dict(binary_sha256=pins[0], library_sha256=pins[1],
                          payloads_sha256=pin, blocks=results, **metadata), indent=2))


if __name__ == "__main__":
    main()
