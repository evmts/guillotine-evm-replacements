"""Validate the Linux EVMC dispatch experiment and reproduce its paired estimates."""
import hashlib
import json
import random
import runpy
from pathlib import Path
from statistics import median

BASE = runpy.run_path(str(Path(__file__).with_name("linux_witness.py")))
require = BASE["require"]
ARCHIVE = Path("results/epyc-admission-20261217")
PATCH = Path("evmc/stateful/witness/admission/engine.patch")
PANELS = {"sequence": "A", "mixed": "B", "fresh": "C"}
CLIENTS = ("geth", "ethrex")
DEFAULT, MATCHED, ORIGINAL, ZERO, EIGHT = range(5)


def schedule(panel):
    """The ten orders pair five rotations with their reverses."""
    rng = random.Random(227101 + ord(PANELS[panel]))
    orders = {}
    for client in CLIENTS:
        for arm in range(5):
            yield client, -1, arm, False
        for arm in (ORIGINAL, ZERO, EIGHT):
            yield client, -1, arm, True
        variants = list(range(5))
        rng.shuffle(variants)
        lines = []
        for shift in range(5):
            line = [variants[(j + shift) % 5] for j in (0, 1, 4, 2, 3)]
            lines.extend([line, line[::-1]])
        rng.shuffle(lines)
        orders[client] = lines
    for rep in range(10):
        for client in rng.sample(CLIENTS, 2):
            for key in orders[client][rep]:
                yield client, rep, key, False


def configuration(client, key, verify):
    if key in (DEFAULT, MATCHED):
        if client == "geth":
            return ("stockhash" if key == MATCHED else "stock", "driver", None, None)
        return ("stock", "lazy-stock" if key == MATCHED else "stock-probe", None, None)
    return ("verify" if verify else "shared", "driver" if client == "geth" else "lazy-ethrex26",
            "common.so" if key == ORIGINAL else "probe.so", {ORIGINAL: None, ZERO: 0, EIGHT: 8}[key])


def validate(rows, refs, panel):
    events = list(schedule(panel))
    require(len(rows) == len(events), "incomplete experiment")
    series = {}
    last = 0
    for row, (client, rep, key, verify) in zip(rows, events):
        require((row["client"], row["rep"]) == (client, rep), "process order")
        expected = configuration(client, key, verify)
        require(tuple(row[k] for k in ("arm", "binary", "vm", "policy")) == expected,
                "wrong control, library or admission policy")
        policy = expected[-1]
        markers = row["markers"]
        if policy is None:
            require(markers == [], "unexpected policy marker")
        else:
            require(type(row["policy"]) is int and markers and
                    all(type(v) is int and v == policy for v in markers), "unconfirmed policy")
        require(last <= row["t"] < row["end"], "overlapping processes")
        last = row["end"]
        times = BASE["validate"](row, refs, panel)
        wall = last - row["t"]
        require(sum(times) <= wall, "validation exceeds process time")
        if rep >= 0:
            series[client, rep, key] = dict(order=row["t"], scored=sum(times[1:]),
                                            first=times[1], rest=sum(times[2:]),
                                            all=sum(times), wall=wall)
    return series


def sha(path):
    return hashlib.sha256(path.read_bytes()).hexdigest()


def check_exclusions(excluded, rows, panel):
    """Keep both parts of the interrupted Geth attempt out of the timing series."""
    if panel != "mixed":
        require(excluded == [], "unexpected exclusion")
        return
    require(len(excluded) == 2, "missing interruption record")
    first, retry = excluded
    require(first["label"] == retry["label"] == ["geth", 25, "shared"]
            and first["reason"] == "affinity" and retry["reason"] == "stale counters on retry",
            "unexpected retry")
    index = next(i for i, r in enumerate(rows) if r["client"] == "geth"
                 and r["rep"] == 5 and r["policy"] == 8)
    require(rows[index - 1]["end"] <= first["t"] < first["end"] <= rows[index]["t"]
            and any(a != [8, 9, 10, 11] for a in first["affinity"]), "invalid affinity rejection")
    clean = [block["stats"]["frames"] for block in rows[index]["blocks"]]
    require(retry["clean"] == clean and retry["previous"] == clean[-1], "incorrect counter history")
    carried = [[a + b for a, b in zip(block, clean[-1])] for block in clean]
    require(retry["retry"] == carried, "unexplained counter change")


def panel_data(root, panel):
    archive = root / ARCHIVE
    manifest = json.loads((archive / "builds.json").read_text())
    bins = manifest["binaries"]
    for parent, names in [(BASE["ARCHIVE"], ("driver", "hash.so", "common.so", "stock-probe")),
                          (Path("results/epyc-deferred-20261217"), ("lazy-ethrex26", "lazy-stock"))]:
        prior = json.loads((root / parent / "builds.json").read_text())["binaries"]
        require(all(bins[k] == prior[k] for k in names), "control binary changed")
    require(len(bytes.fromhex(bins["probe.so"])) == 32 and len(set(bins.values())) == 7,
            "missing or duplicated probe")
    require(sha(root / PATCH) == manifest["patch"], "changed source patch")
    path = archive / (panel + ".jsonl")
    require(sha(path) == manifest["panels"][panel]["data"], "changed process log")
    rows = [json.loads(line) for line in path.read_text().splitlines()]
    data = validate(rows, BASE["references"](root, panel), panel)
    check_exclusions(manifest["panels"][panel]["excluded"], rows, panel)
    return data


def compare(data, client, control, candidate, metric="scored"):
    pairs = {(client, i, label): data[client, i, key] for i in range(10)
             for label, key in (("stock", control), ("shared", candidate))}
    return BASE["COMMON"]["effect"](pairs, client, "stock", metric,
                                    intervals=metric == "scored", pairs=10, seed=227002)


def render(root):
    lines = ["| Client | Transactions | Comparison | Control ms | Trial ms | Paired change (95% interval) | Wins | With warmup | Process wall |",
             "|---|---:|---|---:|---:|---:|---:|---:|---:|"]
    for panel in PANELS:
        data = panel_data(root, panel)
        count = sum(r["transactions"] for r in BASE["references"](root, panel)[1:])
        for client in CLIENTS:
            for title, x, y in [
                ("Unmodified vs default", DEFAULT, ORIGINAL),
                ("Zero vs unmodified", ORIGINAL, ZERO),
                ("Eight vs zero", ZERO, EIGHT),
                ("Eight vs default", DEFAULT, EIGHT),
                ("Eight vs matched control", MATCHED, EIGHT),
            ]:
                ms = [median(data[client, i, k]["scored"] for i in range(10)) / 1e6 for k in (x, y)]
                change, wins, lo, hi = compare(data, client, x, y)
                warm, wall = [compare(data, client, x, y, m)[0] for m in ("all", "wall")]
                lines.append(f"| {client} | {count} | {title} | {ms[0]:.2f} | {ms[1]:.2f} | "
                             f"{change:+.2f}% ({lo:+.2f} to {hi:+.2f}%) | {wins}/10 | "
                             f"{warm:+.2f}% | {wall:+.2f}% |")
    lines.extend([
        "",
        "## What drove the mixed result?",
        "",
        "The first 53 transactions came from block 26,600,107. The next 460 ran in the same "
        "process. The last column repeats the complete 513-transaction comparison after "
        "omitting rounds 5 and 7, which were interrupted between processes. "
        "These are exploratory paired changes.",
        "",
        "| Client | Comparison | First 53 | Next 460 | 513 without interrupted rounds |",
        "|---|---|---:|---:|---:|",
    ])
    data = panel_data(root, "mixed")
    for client in CLIENTS:
        for title, x, y in [("Unmodified vs default", DEFAULT, ORIGINAL),
                            ("Eight vs zero", ZERO, EIGHT), ("Eight vs default", DEFAULT, EIGHT)]:
            first, rest = [compare(data, client, x, y, metric)[0] for metric in ("first", "rest")]
            subset = median(100 * (data[client, i, y]["scored"] / data[client, i, x]["scored"] - 1)
                            for i in range(10) if i not in (5, 7))
            lines.append(f"| {client} | {title} | {first:+.2f}% | {rest:+.2f}% | {subset:+.2f}% |")
    return "\n".join(lines)


if __name__ == "__main__":
    print(render(Path(__file__).resolve().parents[1]))
