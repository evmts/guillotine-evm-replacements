"""Replay the frozen Linux scoring procedure against per-process receipts."""
import hashlib
import itertools
import json
import random
import runpy
from pathlib import Path

COMMON = runpy.run_path(str(Path(__file__).with_name("owned_witness.py")))
require = COMMON["require"]
ARCHIVE = Path("results/epyc-witness-20261217")
ARMS = {"geth": ["stock", "stockhash", "shared"], "ethrex": ["stock", "shared"]}
# Warmup block 26,599,886 precedes each scored group.
PANELS = {
    "sequence": ((26608672, 26608673, 26608674), (408, 376, 257), 346),
    "mixed": ((26600107, 26608787, 26608788, 26608789), (281, 191, 127, 115), 514),
    "fresh": ((26608787, 26608788, 26608789), (191, 127, 115), 0),
}
CONTROLS = (("geth", "stock", "Geth"), ("geth", "stockhash", "Geth, same hashing"),
            ("ethrex", "stock", "ethrex"))


def schedule(panel):
    for client, arms in ARMS.items():
        for arm in arms + ["verify"]:
            yield client, -1, arm
    seed = 182909 if panel == "fresh" else 179701
    rng = random.Random(seed + 1 + len(PANELS[panel][0]))
    orders = {}
    for client, arms in ARMS.items():
        orders[client] = list(itertools.permutations(arms)) * (2 if client == "geth" else 6)
        rng.shuffle(orders[client])
    for rep in range(12):
        for client in rng.sample(list(ARMS), 2):
            for arm in orders[client][rep]:
                yield client, rep, arm


def references(root, panel):
    inputs = root / "results/mainnet-sequence-20261216/inputs.json"
    earlier = json.loads(inputs.read_text())["blocks"]
    source = root / "results/witness-code-20261217/inputs.json"
    blocks = json.loads(source.read_text())["blocks"] if panel == "sequence" else earlier
    return [earlier["26599886"]] + [blocks[str(n)] for n in PANELS[panel][0]]


def validate(row, refs, panel):
    samples = row["affinity"]
    require(len(samples) > 1 and all(a == [8, 9, 10, 11] for a in samples), "CPU affinity changed")
    require(len(row["load"]) == 2 and all(0 <= x < 75 for x in row["load"]), "busy host")
    _, codes, native = PANELS[panel]
    return COMMON["validate_process"](row, refs, (12, *codes), native, stock_hash=False)


def panel_data(root, panel):
    archive = root / ARCHIVE
    plan = json.loads((archive / "builds.json").read_text())["plans"][panel]
    data = (archive / (panel + ".jsonl")).read_bytes()
    require(hashlib.sha256(data).hexdigest() == plan["data"], "changed process log")
    refs = references(root, panel)
    rows = data.splitlines()
    expected = list(schedule(panel))
    require(len(rows) == len(expected), "missing process")
    series = {}
    last = 0
    for line, key in zip(rows, expected):
        row = json.loads(line)
        require((row["client"], row["rep"], row["arm"]) == key, "unexpected process order")
        require(last <= row["t"] < row["end"], "overlapping processes")
        if key == ("ethrex", 3, "shared") and panel == "sequence":
            dropped = plan["excluded"]
            require(tuple(dropped["order"]) == key and last <= dropped["t"] < dropped["end"] <= row["t"]
                    and any(a != [8, 9, 10, 11] for a in dropped["affinity"]), "invalid exclusion")
        last = row["end"]
        times = validate(row, refs, panel)
        require(sum(times) <= last - row["t"], "timer exceeds process duration")
        if key[1] >= 0:
            series[key] = dict(order=row["t"], scored=sum(times[1:]), all=sum(times),
                               first=times[1], remaining=sum(times[2:]), wall=last - row["t"])
    return series


def effect(data, client, control, metric):
    return COMMON["effect"](data, client, control, metric, True, pairs=12, seed=172521)


def render(root):
    lines = [
        "## Shared witness engine on Linux",
        "",
        "On the EPYC 7443P, Guillotine lost to ethrex on 815 transactions. Geth was inconclusive. "
        "Guillotine beat both defaults on the 513-transaction mix, driven by a single 53-transaction block. "
        "Neither client showed a clear win when the other 460 transactions ran separately. "
        "Negative changes mean less elapsed time. These replays exclude full-node persistence.",
        "",
        "| Reference | Scored transactions | Paired change | 95% interval | Wins | Including warmup |",
        "| --- | ---: | ---: | ---: | ---: | ---: |",
    ]
    for panel in PANELS:
        data = panel_data(root, panel)
        count = sum(b["transactions"] for b in references(root, panel)[1:])
        for client, arm, name in CONTROLS:
            change, wins, lo, hi = effect(data, client, arm, "scored")
            full = effect(data, client, arm, "all")[0]
            lines.append(f"| {name} | {count} | {change:+.2f}% | {lo:+.2f} to {hi:+.2f}% "
                         f"| {wins}/12 | {full:+.2f}% |")
    lines.extend(["", "[Linux process records, controls and exclusions](results/epyc-witness-20261217/README.md)",
                  "", "[Follow-up with deferred ethrex jump maps and unchanged controls](results/epyc-deferred-20261217/README.md)",
                  "", "[Preparing interpreter blocks later in Geth and ethrex](results/epyc-admission-20261217/README.md)"])
    return lines


if __name__ == "__main__":
    base = Path(__file__).resolve().parents[1]
    for name in PANELS:
        batch = panel_data(base, name)
        for host, baseline, _ in CONTROLS:
            for field in ("scored", "all", "wall", "first", "remaining"):
                print(name, host, baseline, field, *effect(batch, host, baseline, field))
