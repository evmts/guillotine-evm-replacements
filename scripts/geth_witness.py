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


def digest(path):
    h = hashlib.sha256()
    with path.open("rb") as stream:
        for chunk in iter(lambda: stream.read(1024 * 1024), b""):
            h.update(chunk)
    return h.hexdigest()


def select(path, heights):
    h = hashlib.sha256()
    wanted = set(heights)
    selected = {}
    with path.open("rb") as stream:
        for index, line in enumerate(stream):
            h.update(line)
            if any(index + start in wanted for start in WINDOWS.values()):
                selected[index] = line
    pin = h.hexdigest()
    if pin not in WINDOWS:
        raise ValueError("unrecognized payload stream")
    start = WINDOWS[pin]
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


def verify(binary, library, line, witness, height, tmp):
    p = json.loads(line)["params"][0]
    expected = dict(number=height, hash=p["blockHash"], stateRoot=p["stateRoot"],
                    receiptsRoot=p["receiptsRoot"], gasUsed=int(p["gasUsed"], 16),
                    transactions=len(p["transactions"]))
    block = tmp / "block.json"
    proof = tmp / "witness.rlp"
    block.write_bytes(line)
    proof.write_bytes(witness.read_bytes())
    frames = {}
    for mode in ("stock", "guillotine"):
        counter = tmp / (mode + ".cov")
        counter.write_bytes(bytes(96))
        env = dict(os.environ, BENCH_MODE=mode, COVERAGE=str(counter),
                   GUILLOTINE_EVMC_LIB=str(library), BENCH_JIT="1", FUSION="1",
                   GUILLOTINE_OSAKA_ONLY="1")
        result = subprocess.run([binary, block, proof], env=env, check=True,
                                stdout=subprocess.PIPE, timeout=120)
        actual = json.loads(result.stdout)
        target = dict(expected, replacement=mode == "guillotine")
        if json.dumps(actual, sort_keys=True) != json.dumps(target, sort_keys=True):
            raise ValueError(f"{height} {mode} result mismatch")
        frames[mode] = coverage(counter.read_bytes(), mode)
    if frames["stock"] != frames["guillotine"]:
        raise ValueError(f"{height} frame counts differ: {frames}")
    return dict(expected, witness_sha256=digest(proof), frames=frames)


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    for name in ("binary", "library", "payloads", "witness_dir"):
        parser.add_argument(name, type=Path)
    parser.add_argument("height", type=int, nargs="+")
    args = parser.parse_args()
    if len(set(args.height)) != len(args.height):
        parser.error("duplicate height")
    binary, library = args.binary.resolve(), args.library.resolve()
    pins = (digest(binary), digest(library))
    pin, blocks = select(args.payloads, args.height)
    with tempfile.TemporaryDirectory() as folder:
        results = [verify(binary, library, line, args.witness_dir / f"{n}.rlp", n, Path(folder))
                   for n, line in blocks.items()]
    if pins != (digest(binary), digest(library)):
        raise ValueError("binary or library changed during replay")
    print(json.dumps(dict(binary_sha256=pins[0], library_sha256=pins[1],
                          payloads_sha256=pin, blocks=results), indent=2))


if __name__ == "__main__":
    main()
