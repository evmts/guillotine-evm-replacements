#!/usr/bin/env python3
"""Check frozen Osaka EXPB inputs and compare complete block and RPC receipt records."""
import argparse
import hashlib
import json
from pathlib import Path

# Raw file hashes pin the entire input including withdrawals, requests, versioned
# hashes and fork choice. Independently compare signed bytes across both ranges.
PINS = {
    "train": {
        "payloads.jsonl": "751bb74f0b0b937715c7ee759e7253adf97ae7c8bf6e6127c1b1ab436ae504e0",
        "fcus.jsonl": "6c834b0d183d7050b22b3d1c4a3fecfcb061ef6677d5ba16b7c6496df21eb687",
    },
    "score": {
        "payloads.jsonl": "cf8d81440b661edd566fa6b610bc36b8c0f3fa53b255796c65edd772d84d6e4c",
        "fcus.jsonl": "a7f2b86dbf5a1ac4b270e1543e4d5ef79570fc2916b77f5f62d8c7e45b428eea",
    },
    "reference": {
        "canonical.jsonl": "668685e9fcdb14420110c9fbbee433679df8e6ff4bdbef2ededcfd41fdebca28",
        "receipts.jsonl": "bcdef849495536205260ac6c9b3a1c8c88dfc7189a089f721bc8e4b584eb997c",
    },
}
FIRST = 26608030
TRAIN_PARENT = "0x0799d44ba6b44f6ddd82b541223b1c9318f0bb3f2e24171903ff5577c697e532"


def records(path, pin=None):
    digest = hashlib.sha256()
    with path.open("rb") as stream:
        for line in stream:
            digest.update(line)
            yield json.loads(line)
    if pin is not None and digest.hexdigest() != pin:
        raise ValueError(f"{path} does not match the frozen replay")


def window(path, role, start, count, parent, seen):
    payloads, choices = (records(path / name, pin) for name, pin in PINS[role].items())
    headers = []
    for height in range(start, start + count):
        req, fcu = next(payloads, None), next(choices, None)
        if not req or not fcu or req["id"] != height or fcu["id"] != height:
            raise ValueError(f"missing or misordered input at {height}")
        block = req["params"][0]
        if (int(block["blockNumber"], 16) != height or block["parentHash"] != parent
                or fcu["params"][0]["headBlockHash"] != block["blockHash"]):
            raise ValueError(f"broken chain or fork choice at {height}")
        for raw in block["transactions"]:
            key = hashlib.sha256(bytes.fromhex(raw[2:])).digest()
            if key in seen:
                raise ValueError(f"duplicate signed transaction at {height}")
            if role == "train":
                seen.add(key)
        parent = block["blockHash"]
        headers.append(dict(number=block["blockNumber"], hash=parent,
                            parentHash=block["parentHash"], gasUsed=block["gasUsed"],
                            stateRoot=block["stateRoot"], receiptsRoot=block["receiptsRoot"],
                            transactions=len(block["transactions"])))
    # Exhaust both generators to verify file hashes, even for a complete prefix.
    for stream in (payloads, choices):
        if has_extra_row(stream):
            raise ValueError(f"extra input after {start + count - 1}")
    return headers


def has_extra_row(stream):
    marker = object()
    return next(stream, marker) is not marker


def compare(path, expected, receipts):
    for filename, wanted in (("canonical.jsonl", expected), ("receipts.jsonl", receipts)):
        stream = records(path / filename)
        for i, row in enumerate(wanted):
            actual = next(stream, None)
            if actual is None:
                raise ValueError(f"{path}/{filename} incomplete after {i} blocks")
            if json.dumps(actual, sort_keys=True) != json.dumps(row, sort_keys=True):
                raise ValueError(f"{path}/{filename} mismatch at {FIRST + i}")
        if has_extra_row(stream):
            raise ValueError(f"{path}/{filename} has extra rows")


def check(train, score, reference, results):
    seen = set()
    prior = window(train, "train", FIRST - 100, 100, TRAIN_PARENT, seen)
    headers = window(score, "score", FIRST, 1000, prior[-1]["hash"], seen)
    canonical, receipts = (list(records(reference / name, pin))
                           for name, pin in PINS["reference"].items())
    if headers != canonical or len(receipts) != len(headers):
        raise ValueError("reference does not cover exactly the scored payloads")
    for i, (header, row) in enumerate(zip(headers, receipts)):
        if row[:2] != [FIRST + i, header["transactions"]]:
            raise ValueError(f"receipt coverage mismatch at {FIRST + i}")
    for path in results:
        compare(path, headers, receipts)
    return dict(training_transactions=len(seen), scoring_blocks=len(headers),
                scoring_transactions=sum(b["transactions"] for b in headers),
                gas=sum(int(b["gasUsed"], 16) for b in headers), overlap=0,
                matching_records=[str(p) for p in results])


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    for arg in ("train", "score", "reference"):
        parser.add_argument(arg, type=Path)
    parser.add_argument("results", type=Path, nargs="*")
    args = parser.parse_args()
    try:
        print(json.dumps(check(**vars(args)), indent=2))
    except (ValueError, KeyError, IndexError, TypeError, OSError) as exc:
        parser.error(str(exc))


if __name__ == "__main__":
    main()
