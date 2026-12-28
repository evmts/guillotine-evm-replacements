"""Recompute the five-way point verifier experiment from every client receipt."""
import argparse
import json
import runpy
from pathlib import Path
from statistics import median

ROOT = Path(__file__).resolve().parents[1]
RUN = runpy.run_path(str(Path(__file__).with_name("point_replay.py")))
APPLE = RUN["APPLE"]
require = RUN["require"]
PAIRS = RUN["PAIRS"]
PATH = Path("results/point-evaluation-20261217")
HOSTS = {"m5": "Apple M5", "m3": "Apple M3 Max"}
CLIENTS = {"geth": "Geth", "ethrex": "ethrex"}
CONTRASTS = (
    ("Same verifier", "provider", "combined"),
    ("Combined vs original", "control", "combined"),
    ("Verifier only", "native", "provider"),
    ("VM with client verifier", "native", "vm"),
    ("Verifier with Guillotine", "vm", "combined"),
    ("Hook overhead", "control", "native"),
)


def observation_fields(pairs):
    row = {}
    for name, value in pairs:
        require(name not in row, f"duplicate observation field: {name}")
        row[name] = value
    return row


def audit(lines, data):
    keys = list(RUN["schedule"]())
    require(len(lines) == len(keys), "incomplete observations")
    scores = {}
    end = 0
    for line, case in zip(lines, keys):
        panel, client, rep, cell = case
        row = json.loads(line, object_pairs_hook=observation_fields)
        require(type(row["exit"]) is int and row["t"] >= end, "exit status or overlapping processes")
        end = row["end"]
        result = RUN["check"](row, data, case)
        if client == "geth" and panel == "ten" and row["arm"] != "stock":
            require(row["blocks"][-1]["stats"]["native"] > 0, "missing native Geth execution")
        if rep >= 0:
            result["other"] = result["scored"] - result["point"]
            scores[client, rep, cell] = result
    require(len(scores) == len(CLIENTS) * 5 * PAIRS, "missing comparison")
    return scores


def read(root, host, inputs=None, training=None):
    archive = root / PATH
    source = root / APPLE["ARCHIVE"] / "inputs.json"
    data = json.loads(source.read_bytes())
    APPLE["check_inputs"](root, data)
    if inputs or training:
        require(inputs and training, "supply both original directories")
        APPLE["recheck_transactions"](data, inputs, training)
    builds = json.loads((archive / "point-builds.json").read_bytes())
    require(set(builds) == set(RUN["BINS"]) and len(set(builds.values())) == len(builds),
            "missing or duplicate build")
    previous = root / "results/apple-engine-20261217" / host / "observations.json"
    require(builds["clean.dylib"] == json.loads(previous.read_bytes())["engine"], "different VM")
    for value in builds.values():
        require(len(value) == 64 and bytes.fromhex(value).hex() == value, "invalid build hash")
    files = {f"../{name}.py": root / "scripts" / f"{name}.py" for name in (
        "apple_witness", "apple_replay", "linux_witness", "owned_witness", "geth_witness", "point_replay")}
    files.update({"inputs.json": source, "point-builds.json": archive / "point-builds.json"})
    pins = [f"{APPLE['digest'](path)}  {name}" for name, path in files.items()]
    require((archive / "plan.sha256").read_text().splitlines() == pins, "changed plan")
    raw = archive / f"{host}.jsonl"
    require(APPLE["digest"](raw) == (archive / f"{host}.sha256").read_text().strip(), "raw digest")
    return audit(raw.read_bytes().splitlines(), data)


def compare(scores, client, control, trial):
    pairs = [(scores[client, i, control], scores[client, i, trial]) for i in range(PAIRS)]
    data = {(client, i, label): pair[index] for i, pair in enumerate(pairs)
            for index, label in enumerate(("stock", "shared"))}

    def effect(metric, interval=False):
        return RUN["R"]["COMMON"]["effect"](data, client, "stock", metric, interval,
                                            pairs=PAIRS, seed=241521)

    delta, wins, left, right = effect("scored", True)
    result = dict(delta=delta, left=left, right=right, wins=wins)
    for i, key in enumerate(("base", "trial")):
        result[key] = median(pair[i]["scored"] for pair in pairs) / 1e6
    for key in ("wall", "all", "other"):
        result[key] = effect(key)[0]
    for before, key in enumerate(("trial_first", "base_first")):
        result[key] = median(100 * (b["scored"] / a["scored"] - 1) for a, b in pairs
                             if (a["order"] < b["order"]) == before)
    return result


def interval(c):
    return f"{c['delta']:+.2f}% ({c['left']:+.2f} to {c['right']:+.2f}%)"


def tables(scores):
    lines = ["| Client | Test | Base ms | Trial ms | Change (95% interval) | Wins | Process wall |",
             "|---|---|---:|---:|---:|---:|---:|"]
    more = ["| Client | Test | Base first | Trial first | With warmup | Other nine blocks |",
            "|---|---|---:|---:|---:|---:|"]
    for client, label in CLIENTS.items():
        for name, base, trial in CONTRASTS:
            c = compare(scores, client, base, trial)
            lines.append(f"| {label} | {name} | {c['base']:.2f} | {c['trial']:.2f} | "
                         f"{interval(c)} | {c['wins']}/{PAIRS} | {c['wall']:+.2f}% |")
            more.append(f"| {label} | {name} | {c['base_first']:+.2f}% | {c['trial_first']:+.2f}% | "
                        f"{c['all']:+.2f}% | {c['other']:+.2f}% |")
    return "\n".join(lines + [""] + more)


def render(root):
    lines = [
        "### Geth and ethrex with the same point verifier", "",
        "Both EVMs use the same standalone Voltaire verifier. These ten-block mainnet witness "
        "replays include one cold proof. The change includes Guillotine’s code sharing. "
        "Negative values mean less time. Each process has a separate 33-transaction warmup.", "",
        "| Host | Client | Default VM ms | Guillotine ms | Change (95% interval) | Wins | Process wall |",
        "|---|---|---:|---:|---:|---:|---:|",
    ]
    for host, machine in HOSTS.items():
        scores = read(root, host)
        for client, label in CLIENTS.items():
            c = compare(scores, client, "provider", "combined")
            lines.append(f"| {machine} | {label} | {c['base']:.2f} | {c['trial']:.2f} | "
                         f"{interval(c)} | {c['wins']}/{PAIRS} | {c['wall']:+.2f}% |")
    return lines + ["", f"[Original defaults, verifier effects and raw observations]({PATH}/README.md)"]


if __name__ == "__main__":
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--inputs", type=Path)
    parser.add_argument("--training", type=Path)
    args = parser.parse_args()
    for host, machine in HOSTS.items():
        print(f"## {machine}\n")
        print(tables(read(ROOT, host, args.inputs, args.training)))
        print()
