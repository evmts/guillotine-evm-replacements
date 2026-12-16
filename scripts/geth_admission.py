"""Bound hosted JIT admission credit from an instrumented Geth witness run."""
import argparse
from collections import Counter
import json
from pathlib import Path
import re


def credit(gas):
    # JitCache.recordWork rounds each nonzero frame up to at least one unit.
    return max(gas >> 3, int(gas > 0))


def audit(control, traced, lines):
    # Only the host executable may differ. Check the roots, receipts, frame
    # counts, tier counters, library, and the hashes of all replay inputs.
    if not control.get("prior_sha256") or not control.get("blocks"):
        raise ValueError("expected a paired witness report with prior blocks")
    if not traced.get("binary_sha256") or traced["binary_sha256"] == control["binary_sha256"]:
        raise ValueError("expected separate control and instrumented builds")
    if dict(traced, binary_sha256=control["binary_sha256"]) != control:
        raise ValueError("instrumented replay differs from control")
    lines = iter(lines)
    results = []
    for block in control["blocks"]:
        work, lengths, prior = Counter(), {}, set()
        counts = Counter()
        peak = 0
        possible = 0
        if not block.get("prior_blocks"):
            raise ValueError("missing prior blocks")
        for row in [*block["prior_blocks"], block]:
            frames = sum(row["frames"]["guillotine"])
            stats = row["stats"]["guillotine"]
            if stats["interpreted"] != frames or stats["native"] or stats["compiled"]:
                raise ValueError("expected interpreter-only observations")
            for _ in range(frames):
                match = re.fullmatch(r"WORK ([0-9a-f]{64}) ([1-9][0-9]*) ([0-9]+)\n?", next(lines, ""))
                if not match:
                    raise ValueError("invalid or missing frame")
                key, size, gas = match.groups()
                size = int(size)
                if size < 256:
                    if row is block:
                        counts["below_minimum_size"] += 1
                    continue
                if int(key, 16) == 0 or lengths.setdefault(key, size) != size:
                    raise ValueError("unknown or inconsistent code identity")
                if row is block:
                    if key in prior:
                        counts["seen_in_prior"] += 1
                    elif key in work:
                        counts["repeat_in_block"] += 1
                    else:
                        counts["first_seen"] += 1
                    required = (500_000 + 512 * max(512, size)) >> 3
                    peak = max(peak, work[key] / required)
                    possible += int(work[key] >= required)
                else:
                    prior.add(key)
                # Frames finish in postorder. A descendant may even be
                # credited before its ancestor's lookup in this upper bound.
                work[key] += credit(int(gas))
        results.append(dict(number=block["number"], counts=dict(counts),
                            max_credit_fraction=peak, possible_admissions=possible))
    if next(lines, None) is not None:
        raise ValueError("extra frames")
    return results


if __name__ == "__main__":
    parser = argparse.ArgumentParser(description=__doc__)
    for name in ("control", "traced", "trace"):
        parser.add_argument(name, type=Path)
    args = parser.parse_args()
    with args.trace.open() as stream:
        result = audit(json.loads(args.control.read_text()), json.loads(args.traced.read_text()), stream)
    print(json.dumps(result, indent=2))
