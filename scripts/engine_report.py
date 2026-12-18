"""Independently recover the Apple engine transition from the raw clients' receipts."""
import argparse
import json
import hashlib
from pathlib import Path
from statistics import median
import runpy

ROOT = Path(__file__).resolve().parents[1]
RUN = runpy.run_path(str(Path(__file__).with_name("engine_replay.py")))
OLD = RUN["AUDIT"]
require = RUN["require"]
PATH = Path("results/apple-engine-20261217")
HOSTS = {"m3": "Apple M3 Max", "m5": "Apple M5"}
ENGINE = "146c82bdae46d764c8db9e18c93b809cfcceb671810f94e33946248afb786a3b"


def read(root, host, inputs=None, training=None):
    archive = root / PATH / host
    data = OLD["references"](root)
    require(data == json.loads((root / OLD["ARCHIVE"] / "inputs.json").read_bytes()), "input mismatch")
    if inputs or training:
        require(inputs and training, "provide inputs and training together")
        OLD["recheck_transactions"](data, inputs, training)
    previous = json.loads((root / OLD["ARCHIVE"] / "native.json").read_bytes())
    pinned = json.loads((archive / "observations.json").read_bytes())
    require(pinned["engine"] == ENGINE, "unexpected adapter build")
    for f in ("plan.md", "samples.jsonl"):
        require(OLD["digest"](archive / f) == pinned[f], f)
    # The only change to the independently launched M5 runner was its CPU guard.
    source = (root / "scripts/engine_replay.py").read_bytes()
    require(source.count(b"Apple M3 Max") == 1, "ambiguous guard")
    source = source.replace(b"Apple M3 Max", HOSTS[host].encode())
    require(hashlib.sha256(source).hexdigest() == pinned["engine_replay.py"], "runner or CPU changed")
    for f in ("apple_witness.py", "apple_replay.py", "linux_witness.py",
              "owned_witness.py", "geth_witness.py"):
        require(OLD["digest"](root / "scripts" / f) == pinned[f], f)
    rows = (archive / "samples.jsonl").read_bytes().splitlines()
    return RUN["audit"](rows, data, ENGINE, previous)


def comparison(scores, panel, client, control):
    data = {(c, i, "shared" if arm == "current" else arm): row
            for (p, c, i, arm), row in scores.items() if p == panel and c == client}
    result = OLD["comparison"](data, client, control)
    effect = RUN["REPLAY"]["COMMON"]["effect"]
    delta, wins, left, right = effect(data, client, control, "scored", True, pairs=12, seed=240521)
    require((delta, wins) == (result["delta"], result["wins"]), "inconsistent paired effect")
    result.update(left=left, right=right)
    for metric in ("wall", "all"):
        result[metric] = OLD["comparison"](data, client, control, metric)["delta"]
    if panel == "ten":
        result["point"] = OLD["comparison"](data, client, control, "point")["delta"]
    return result


def tables(scores):
    summary = [
        "| Client | Transactions | Reference | Reference ms | Current ms | Change (95% interval) | Wins | Wall time |",
        "|---|---:|---|---:|---:|---:|---:|---:|"]
    sensitivity = [
        "| Client | Transactions | Reference | Reference first | Current first | Drop one round | With warmup | Block 26,608,601 |",
        "|---|---:|---|---:|---:|---:|---:|---:|"]
    for panel, count in (("ten", "1,579"), ("sequence", "815")):
        for client, label in (("geth", "Geth"), ("ethrex", "ethrex")):
            for control in ("stock", "previous"):
                c = comparison(scores, panel, client, control)
                prefix = f"| {label} | {count} | {control} |"
                summary.append(f"{prefix} {c['base']:.2f} | {c['trial']:.2f} | {c['delta']:+.2f}% "
                               f"({c['left']:+.2f} to {c['right']:+.2f}%) | {c['wins']}/12 | {c['wall']:+.2f}% |")
                point = f"{c['point']:+.2f}%" if panel == "ten" else "—"
                sensitivity.append(f"{prefix} {c['first']:+.2f}% | {c['second']:+.2f}% | "
                                   f"{c['lo']:+.2f} to {c['hi']:+.2f}% | {c['all']:+.2f}% | {point} |")
    point = [
        "The following diagnostic describes the block that first invokes KZG. "
        "The last column recomputes the paired change on the other nine blocks against stock. "
        "It is exploratory and includes any effects of having already run the omitted block.",
        "",
        "| Client | Arm | Block 26,608,601 ms | Share of scored time | Other nine vs stock |",
        "|---|---|---:|---:|---:|",
    ]
    for c, label in (("geth", "Geth"), ("ethrex", "ethrex")):
        reference = [scores["ten", c, i, "stock"] for i in range(12)]
        for arm in RUN["ARMS"]:
            runs = [scores["ten", c, i, arm] for i in range(12)]
            value = median(r["point"] for r in runs) / 1e6
            share = median(r["point_share"] for r in runs)
            change = median(100 * ((r["scored"] - r["point"]) / (b["scored"] - b["point"]) - 1)
                            for r, b in zip(runs, reference))
            delta = "—" if arm == "stock" else f"{change:+.2f}%"
            point.append(f"| {label} | {arm} | {value:.2f} | {share:.2f}% | {delta} |")
    return "\n".join(summary + [""] + sensitivity + [""] + point)


def render(root):
    lines = [
        "### Current witness adapter and client defaults",
        "",
        "Ten mainnet blocks after a separate 33-transaction warmup. "
        "Both clients use the same bca6022b adapter. Validation includes first use of KZG. "
        "Changes are medians of 12 paired elapsed-time differences. Negative means faster.",
        "",
        "| Host | Client | Default ms | Current ms | Change (95% interval) | Wins | Process wall |",
        "|---|---|---:|---:|---:|---:|---:|",
    ]
    for host, machine in HOSTS.items():
        scores = read(root, host)
        for client, label in (("geth", "Geth"), ("ethrex", "ethrex")):
            c = comparison(scores, "ten", client, "stock")
            lines.append(f"| {machine} | {label} | {c['base']:.2f} | {c['trial']:.2f} | {c['delta']:+.2f}% "
                         f"({c['left']:+.2f} to {c['right']:+.2f}%) | {c['wins']}/12 | {c['wall']:+.2f}% |")
    return lines + ["", f"[Previous engine, order effects and raw observations]({PATH}/README.md)"]


if __name__ == "__main__":
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--inputs", type=Path)
    parser.add_argument("--training", type=Path)
    args = parser.parse_args()
    for host, machine in HOSTS.items():
        print(f"## {machine}\n")
        print(tables(read(ROOT, host, args.inputs, args.training)))
        print()
