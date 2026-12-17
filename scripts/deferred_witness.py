"""Check the four ethrex binaries and replay order before computing paired changes."""
import hashlib
import json
import random
import runpy
from pathlib import Path
from statistics import median

BASE = runpy.run_path(str(Path(__file__).with_name("linux_witness.py")))
require = BASE["require"]
ARCHIVE = Path("results/epyc-deferred-20261217")
PATCHES = Path("evmc/stateful/witness/deferred")
PANELS = {"sequence": "A", "mixed": "B", "fresh": "C"}
STOCK, SHARED, LATE_STOCK, LATE_SHARED = [
    (late, arm) for late in (False, True) for arm in ("stock", "shared")
]
COMPARISONS = [
    ("Guillotine vs original LEVM", STOCK, SHARED),
    ("Deferred Guillotine vs original LEVM", STOCK, LATE_SHARED),
    ("Guillotine vs LEVM, both deferred", LATE_STOCK, LATE_SHARED),
    ("Deferral within Guillotine", SHARED, LATE_SHARED),
    ("Deferral within LEVM", STOCK, LATE_STOCK),
]


def schedule(panel):
    for late in (False, True):
        for arm in ("stock", "shared", "verify"):
            yield -1, late, arm
    # Each arm occurs three times in each position and leads each peer six times.
    rng = random.Random(187098 + ord(PANELS[panel]))
    variants = [STOCK, SHARED, LATE_STOCK, LATE_SHARED]
    lines = []
    for _ in range(3):
        rng.shuffle(variants)
        for shift in range(4):
            lines.append([variants[(i + shift) % 4] for i in (0, 1, 3, 2)])
    rng.shuffle(lines)
    for rep, line in enumerate(lines):
        for late, arm in line:
            yield rep, late, arm


def validate(rows, refs, panel):
    plan = list(schedule(panel))
    require(len(rows) == len(plan), "missing process")
    last = 0
    series = {}
    for row, (rep, late, arm) in zip(rows, plan):
        require(row["client"] == "ethrex" and row["rep"] == rep
                and row["deferred"] is late and row["arm"] == arm, "unexpected arm or order")
        require(last <= row["t"] < row["end"], "overlapping processes")
        last = row["end"]
        times = BASE["validate"](row, refs, panel)
        wall = last - row["t"]
        require(sum(times) <= wall, "timer exceeds process duration")
        if rep >= 0:
            series[rep, (late, arm)] = dict(order=row["t"], scored=sum(times[1:]),
                                            all=sum(times), wall=wall)
    return series


def sha(path):
    return hashlib.sha256(path.read_bytes()).hexdigest()


def panel_data(root, panel):
    archive = root / ARCHIVE
    manifest = json.loads((archive / "builds.json").read_text())
    prior = json.loads((root / BASE["ARCHIVE"] / "builds.json").read_text())
    for key in ("stock-probe", "adapter-iso", "common.so"):
        require(manifest["binaries"][key] == prior["binaries"][key], "control binary changed")
    for key in ("lazy-stock", "lazy-ethrex26"):
        require(len(bytes.fromhex(manifest["binaries"][key])) == 32, "bad binary digest")
    require(len(set(manifest["binaries"].values())) == 5, "duplicate binary")
    for name in ("account.patch", "stock.patch", "adapter.patch"):
        require(sha(root / PATCHES / name) == manifest["patches"][name], "changed source patch")
    path = archive / (panel + ".jsonl")
    require(sha(path) == manifest["plans"][panel]["data"], "changed process log")
    return validate([json.loads(line) for line in path.read_text().splitlines()],
                    BASE["references"](root, panel), panel)


def compare(data, x, y, metric="scored"):
    paired = {("ethrex", i, key): data[i, arm] for i in range(12)
              for key, arm in (("stock", x), ("shared", y))}
    return BASE["COMMON"]["effect"](paired, "ethrex", "stock", metric,
                                     metric == "scored", pairs=12, seed=187002)


def table(root):
    yield "| Transactions | Comparison | Reference ms | Test ms | Paired change (95% interval) | Wins | With warmup | Process wall |"
    yield "| ---: | --- | ---: | ---: | ---: | ---: | ---: | ---: |"
    for panel in PANELS:
        series = panel_data(root, panel)
        count = sum(b["transactions"] for b in BASE["references"](root, panel)[1:])
        for label, x, y in COMPARISONS:
            ms = [median(series[i, arm]["scored"] for i in range(12)) / 1e6 for arm in (x, y)]
            change, wins, lo, hi = compare(series, x, y)
            full, wall = [compare(series, x, y, key)[0] for key in ("all", "wall")]
            yield (f"| {count} | {label} | {ms[0]:.2f} | {ms[1]:.2f} | "
                   f"{change:+.2f}% ({lo:+.2f} to {hi:+.2f}%) | {wins}/12 | "
                   f"{full:+.2f}% | {wall:+.2f}% |")


if __name__ == "__main__":
    print(*table(Path(__file__).resolve().parents[1]), sep="\n")
