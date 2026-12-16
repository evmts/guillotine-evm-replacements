"""Compare strict Reth dispatch traces from two untimed, prewarming-disabled runs."""

import argparse
import json
from pathlib import Path
import re
import sys

import replay
from replay import check

sys.path.insert(0, str(Path(__file__).resolve().parents[2] / "scripts"))
import check_expb


def compare(stock, candidate, counts, revision=14):
    """Read one root at a time. Sibling calls increase frames without increasing depth."""
    roots = frames = blocks = 0

    def pair():
        a, b = next(stock, None), next(candidate, None)
        check(a is not None and b is not None, ("incomplete trace", blocks, roots))
        depth, n = a["max_depth"], a["frames"]
        check(type(depth) is int and type(n) is int and 0 <= depth < n
              and (depth == 0) == (n == 1), ("invalid call tree", blocks, roots))
        replay.verify_pair(a, b, n, revision=revision, depth=depth)
        check(re.fullmatch(r"0x[0-9a-f]{64}", a["children"]) is not None
              and (int(a["children"], 16) == 0) == (n == 1), "child digest")
        check(a["status"] in ("success", "revert", "out_of_gas", "halt"), "status")
        check(0 <= a["left"] <= a["gas"], "gas")
        return a

    for count in counts:
        systems = []
        transactions = 0
        while len(systems) < 4:
            event = pair()
            frames += event["frames"]
            roots += 1
            if event["system"]:
                check(event["status"] == "success", "failed system call")
                systems.append(event)
            else:
                transactions += 1
                # Plain transfers and direct precompiles need no interpreter.
                check(len(systems) == 2 and transactions <= count, ("unexpected root", blocks))
        replay.verify_group(systems, None, 0)
        blocks += 1
    check(blocks and roots > 4 * blocks, "missing transaction execution")
    marker = object()
    for stream in (stock, candidate):
        check(next(stream, marker) is marker, "trailing execution")
    return dict(blocks=blocks, roots=roots, frames=frames)


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    for name in ("train", "score", "reference", "stock", "guillotine"):
        parser.add_argument(name, type=Path)
    args = parser.parse_args()
    check(args.stock.resolve() != args.guillotine.resolve(), "distinct run directories required")
    result = check_expb.check(args.train, args.score, args.reference, [args.stock, args.guillotine])
    headers = check_expb.records(args.reference / "canonical.jsonl",
                                 check_expb.PINS["reference"]["canonical.jsonl"])
    with (args.stock / "dispatch.jsonl").open() as stock, (
            args.guillotine / "dispatch.jsonl").open() as candidate:
        result["dispatch"] = compare(map(json.loads, stock), map(json.loads, candidate),
                                     (h["transactions"] for h in headers))
    log = args.guillotine / "node.log"
    with log.open() as stream:
        stats = "".join(line for line in stream if line.startswith(("RETH_EVMC_STATS ", "RETH_WB_STATS ")))
    result["counters"] = replay.verify_stats(stats, result["dispatch"]["frames"])
    print(json.dumps(result, indent=2))


if __name__ == "__main__":
    main()
