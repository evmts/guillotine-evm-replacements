"""Validate and summarize the experimental witness-code measurements."""
import argparse
import csv
import json
import random
from collections import Counter
from itertools import permutations
from pathlib import Path
from statistics import median

ARCHIVE = Path("results/witness-code-20261216")
INPUTS = Path("results/mainnet-sequence-20261216/inputs.json")
WARM = (26599538, 26599886, 26600107, 26607954, 26608018, 26608340, 26608601, 26608602)
SEQUENCE = (26608787, 26608788, 26608789)
PANELS = {
    "main": (WARM[:1], SEQUENCE),
    "heavy": (WARM[:1], (26600107,)),
    "long": (WARM, SEQUENCE),
}
FIELDS = "client sample round position engine interpreted native reused_digests".split()
FIELDS += [f"ns_{h}" for h in WARM + SEQUENCE]


def orders(client, name):
    if client == "ethrex" and name != "long":
        # All five arms occupy every position and precede each other equally often.
        rng = random.Random(104769)
        possible = list(permutations(["stock", "current", "host", "separate", "shared"]))
        rounds = []
        for _ in range(3):
            rotation = rng.choice(possible)
            for _ in range(5):
                rounds.extend([rotation, rotation[::-1]])
                rotation = rotation[1:] + rotation[:1]
    else:
        rng = random.Random(106113 if client == "geth" else 104888)
        rounds = list(permutations(["stock", "current", "shared"])) * (3 if name == "long" else 5)
    rng.shuffle(rounds)
    return rounds


def load(directory, inputs):
    builds = json.loads((directory / "builds.json").read_text())
    refs = json.loads(inputs.read_text())["blocks"]
    frames = {h: sum(refs[str(h)]["frames"]) for h in WARM + SEQUENCE}
    with (directory / "samples.csv").open(newline="") as handle:
        reader = csv.reader(handle)
        if next(reader, None) != FIELDS:
            raise ValueError("invalid timing columns")
        rows = list(reader)
    panels = {}
    cursor = 0
    for client in ("geth", "ethrex"):
        for name, (warm, scored) in PANELS.items():
            heights = warm + scored
            expected = sum(frames[h] for h in heights)
            checks = builds[client]["qualification"][name]
            if set(checks) != {str(h) for h in heights}:
                raise ValueError("missing block qualification")
            for h in heights:
                counts = checks[str(h)]
                if len(counts) != 5 or any(type(v) is not int or v < 0 for v in counts):
                    raise ValueError("invalid code counters")
                calls, hits, misses, requests, size = counts
                if (not calls or not hits or hits + misses != requests or not size or
                        (client == "ethrex" and calls != requests)):
                    raise ValueError("inconsistent code verification")
            rounds = []
            for i, order in enumerate(orders(client, name)):
                batch = {}
                for pos, engine in enumerate(order):
                    if cursor >= len(rows):
                        raise ValueError("incomplete schedule")
                    row = rows[cursor]
                    cursor += 1
                    if len(row) != len(FIELDS) or row[:5] != [client, name, str(i), str(pos), engine]:
                        raise ValueError(f"unexpected process at row {cursor}")
                    interpreted, native = map(int, row[5:7])
                    if min(interpreted, native) < 0 or interpreted + native != (0 if engine == "stock" else expected):
                        raise ValueError("frame mismatch")
                    if client == "ethrex":
                        if row[7] or (engine != "stock" and native != {"main": 0, "heavy": 416, "long": 1124}[name]):
                            raise ValueError("incorrect ethrex dispatch")
                    elif engine == "shared" and not 0 < int(row[7]) <= expected:
                        raise ValueError("missing Geth digest reuse")
                    elif engine != "shared" and row[7] != "0":
                        raise ValueError("incorrect Geth digest reuse")
                    times = {h: int(t) for h, t in zip(WARM + SEQUENCE, row[8:]) if t}
                    if tuple(times) != heights or min(times.values()) <= 0:
                        raise ValueError("invalid timed heights")
                    batch[engine] = (sum(times[h] for h in scored), sum(times.values()), pos)
                rounds.append(batch)
            panels[client, name] = rounds
    if cursor != len(rows):
        raise ValueError("unexpected extra samples")
    return panels


def comparison(rounds, control, candidate, clock):
    left = [r[control][clock] for r in rounds]
    right = [r[candidate][clock] for r in rounds]
    delta = [100 * (b / a - 1) for a, b in zip(left, right)]
    order = [r[control][2] < r[candidate][2] for r in rounds]
    if Counter(order)[True] != len(rounds) // 2:
        raise ValueError("unbalanced order")
    return median(left) / 1e6, median(right) / 1e6, median(delta), sum(x < 0 for x in delta)


def render(root):
    lines = [
        "### Reusing verified contract code in witness replay",
        "",
        "These experimental Geth and ethrex adapters reuse work from witness preparation. "
        "The table compares each with its host’s default EVM on the M3 Max. "
        "The Geth clock includes database construction with the same Keccak implementation on both sides. "
        "The ethrex clock covers stateless validation. "
        f"[Boundaries, controls and raw data]({ARCHIVE.as_posix()}/README.md)",
        "",
        "| Client | Scored blocks | Warmup | Stock ms | Prototype ms | Paired time change | Wins | With warmup |",
        "| --- | --- | ---: | ---: | ---: | ---: | ---: | ---: |",
    ]
    for (client, name), rounds in load(root / ARCHIVE, root / INPUTS).items():
        a, b, change, wins = comparison(rounds, "stock", "shared", 0)
        inclusive = comparison(rounds, "stock", "shared", 1)[2]
        title = "Geth" if client == "geth" else client
        window = "26,600,107" if name == "heavy" else "26,608,787–789"
        lines.append(f"| {title} | {window} | {len(PANELS[name][0])} | {a:.3f} | {b:.3f} | "
                     f"{change:+.2f}% | {wins}/{len(rounds)} | {inclusive:+.2f}% |")
    return lines


def intervals(root):
    """Resample process pairs within each execution order."""
    for (client, name), rounds in load(root / ARCHIVE, root / INPUTS).items():
        seed = 105000 if client == "geth" else 104000 if name == "long" else 103000
        for control in ("stock", "current"):
            for index, clock in enumerate(("scored", "inclusive")):
                rng = random.Random(seed)
                strata = [[], []]
                for batch in rounds:
                    a, b = batch[control], batch["shared"]
                    strata[int(a[2] > b[2])].append(100 * (b[index] / a[index] - 1))
                first, last = strata
                half = len(rounds) // 2
                if len(first) != half or len(last) != half:
                    raise ValueError("unbalanced order")
                values = sorted(median(rng.choices(first, k=half) + rng.choices(last, k=half))
                                for _ in range(10000))
                change = median(first + last)
                yield (f"{client} {name} vs {control} {clock} {change:+.2f}% "
                       f"[{values[249]:+.2f}, {values[9749]:+.2f}]")


if __name__ == "__main__":
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--intervals", action="store_true")
    report = intervals if parser.parse_args().intervals else render
    print("\n".join(report(Path(__file__).resolve().parents[1])))
