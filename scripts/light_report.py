"""Reconcile light-block results with stock Geth, frozen inputs and proof counters."""
import argparse
import hashlib
import json
from pathlib import Path
import runpy
from statistics import median

ROOT = Path(__file__).resolve().parents[1]
DIR = Path("results/light-replay-20261217")
POINT_DIR = Path("results/point-evaluation-20261217")
RUN = runpy.run_path(str(Path(__file__).with_name("light_replay.py")))
A = RUN["A"]
C = RUN["C"]
require = RUN["require"]
PAIRS = RUN["PAIRS"]
WARM = str(RUN["WARM"])
WINDOW = "cf8d81440b661edd566fa6b610bc36b8c0f3fa53b255796c65edd772d84d6e4c"
HOSTS = {"m3": "M3 Max", "m5": "M5"}
CLIENTS = {"geth": "Geth", "ethrex": "ethrex"}


def recheck(root, witnesses, streams):
    """Verify the height selection and exact signed input split against the original streams."""
    old = A["references"](root)
    A["recheck_transactions"](old, witnesses, streams)
    window = streams / "expb-26608029-1000/payloads.jsonl"
    require(A["digest"](window) == WINDOW, "changed mainnet payload stream")
    excluded = set(map(int, old["ref"])) | {26608802, 26608976, 26609001}
    choices, new = [], []
    with window.open("rb") as f:
        for number, line in enumerate(f, 26608030):
            payload = json.loads(line)["params"][0]
            require(int(payload["blockNumber"], 16) == number, "unexpected height")
            if number >= 26608600 and number not in excluded and len(payload["transactions"]) > 1:
                choices.append((int(payload["gasUsed"], 16), number))
            if number in RUN["BLOCKS"]:
                ref = inputs(root, number)["ref"][str(number)]
                require(hashlib.sha256(line).hexdigest() == ref["sha256"]["json"], "payload digest")
                for ext in ("json", "block", "rlp"):
                    require(A["digest"](witnesses / f"{number}.{ext}") == ref["sha256"][ext], ext)
                new.extend(A["transactions"](line))
    require([n for _, n in sorted(choices)[:2]] == list(RUN["BLOCKS"]), "selection changed")
    require(len(new) == 98, "wrong scored transaction count")
    earlier = [tx for n in old["ref"]
               for tx in A["transactions"]((witnesses / f"{n}.json").read_bytes())]
    training = []
    for name in old["training"]:
        with (streams / name / "payloads.jsonl").open("rb") as f:
            training.append([t for line in f for t in A["transactions"](line)])
    A["check_split"](earlier, new, training)


def inputs(root, number):
    base = root / DIR
    ordered = [f"../{n}.py" for n in ("light_replay", "point_replay", "apple_witness", "apple_replay",
                                       "linux_witness", "owned_witness", "geth_witness")]
    files = {key: root / "scripts" / Path(key).name for key in ordered}
    files.update({"../plan.md": base / "plan.md", "../plan-next.md": base / "plan-next.md",
                  f"{number}-inputs.json": base / f"{number}-inputs.json",
                  "point-builds.json": root / POINT_DIR / "point-builds.json"})
    pins = [f"{A['digest'](path)}  {key}" for key, path in files.items()]
    require(pins == (base / f"{number}.sha256").read_text().splitlines(), "changed inputs or runner")
    data = json.loads((base / f"{number}-inputs.json").read_bytes())
    old = A["references"](root)
    for k in ("training", "binaries"):
        require(data[k] == old[k], f"changed {k}")
    for k in ("ref", "codes"):
        require(set(data[k]) == {WARM, str(number)} and data[k][WARM] == old[k][WARM], "wrong warmup")
    ref = data["ref"][str(number)]
    require(ref["number"] == number and RUN["BLOCKS"][number] == (ref["transactions"], ref["gasUsed"]),
            "unexpected block")
    require(len(ref["frames"]) == 6 and ref["frames"][2:5] == [0, 0, 4], "wrong frame accounting")
    require(set(data["native"]) == {str(number)} and type(data["native"][str(number)]) is int,
            "bad native frame constraint")
    return data


def audit(lines, data, number):
    cases = list(RUN["order"](number))
    require(len(lines) == len(cases) == 154, "incomplete series")
    scores = {}
    end = 0
    for line, case in zip(lines, cases):
        row = json.loads(line)
        require(row["t"] >= end, "concurrent launches")
        result = RUN["validate"](row, data, case)
        end = row["end"]
        _, client, rep, cell = case
        if rep >= 0:
            scores[client, rep, cell] = result
    require(len(scores) == 144, "missing trials")
    return scores


def check_rejections(record, number, data):
    require(record["incomplete_sha256"] != data["ref"][str(number)]["sha256"]["rlp"],
            "incomplete input matched the final witness")
    children = record["supplemented"]
    require(len(set(children)) == len(children) == {26608745: 3, 26609014: 1}[number],
            "missing or duplicate sibling")
    for value in [record["incomplete_sha256"], *(s.removeprefix("0x") for s in children)]:
        require(len(value) == 64 and bytes.fromhex(value).hex() == value, "malformed hash")
    required = {f"{client}-{arm}" for client in CLIENTS for arm in RUN["CELLS"]}
    require(set(record["rejections"]) == required, "missing negative control")
    for name, rejection in record["rejections"].items():
        expected = 1 if name.startswith("geth-") else 101
        require(type(rejection["exit"]) is int and rejection["exit"] == expected and
                rejection["missing"] in children, "negative control missing the expected trie error")


def read(root, host, number):
    data = inputs(root, number)
    errors = json.loads((root / DIR / "rejections.json").read_bytes())
    check_rejections(errors[str(number)], number, data)
    path = root / DIR / host / f"{number}.jsonl"
    require(A["digest"](path) == (root / DIR / host / f"{number}.digest").read_text().strip(), "raw log")
    return audit(path.read_bytes().splitlines(), data, number)


def compare(scores, client, control):
    pairs = [(scores[client, i, control], scores[client, i, "combined"]) for i in range(PAIRS)]
    data = {(client, i, label): pair[ix] for i, pair in enumerate(pairs)
            for ix, label in enumerate(("stock", "shared"))}
    delta, wins, lo, hi = C["effect"](data, client, "stock", "scored", True,
                                      pairs=PAIRS, seed=RUN["SEED"])
    result = dict(delta=delta, wins=wins, lo=lo, hi=hi,
                  base=median(x["scored"] for x, _ in pairs) / 1e6,
                  trial=median(y["scored"] for _, y in pairs) / 1e6,
                  native=sorted({y["native"] for _, y in pairs}))
    for k in ("all", "wall"):
        result[k] = C["effect"](data, client, "stock", k, pairs=PAIRS)[0]
    for flag, field in ((True, "base_first"), (False, "trial_first")):
        result[field] = median(100 * (y["scored"] / x["scored"] - 1) for x, y in pairs
                               if (x["order"] < y["order"]) == flag)
    result["extra_warm"] = median((y["all"] - y["scored"]) - (x["all"] - x["scored"])
                                  for x, y in pairs) / 1e6
    result["extra_other"] = median((y["wall"] - y["all"]) - (x["wall"] - x["all"])
                                   for x, y in pairs) / 1e6
    result["extra_scored"] = median(y["scored"] - x["scored"] for x, y in pairs) / 1e6
    return result


def table(root, host, controls):
    lines = ["| Height | Client | Control | Base ms | Guillotine ms | Change (95% interval) | Wins | With warmup | Wall |",
             "|---:|---|---|---:|---:|---:|---:|---:|---:|"]
    for n in RUN["BLOCKS"]:
        scores = read(root, host, n)
        for client, label in CLIENTS.items():
            for key, name in controls.items():
                d = compare(scores, client, key)
                lines.append(f"| {n:,} | {label} | {name} | {d['base']:.3f} | {d['trial']:.3f} | "
                             f"{d['delta']:+.2f}% ({d['lo']:+.2f} to {d['hi']:+.2f}%) | "
                             f"{d['wins']}/{PAIRS} | {d['all']:+.2f}% | {d['wall']:+.2f}% |")
    return lines


def render(root):
    lines = ["### Two light blocks on Apple silicon", "",
             "Each process validates one new mainnet block after the same 33-transaction warmup. "
             "These blocks make no point verification calls. Negative means less time for Guillotine.", ""]
    for host, label in HOSTS.items():
        lines += [f"#### {label}", "", *table(root, host, {"control": "Original"}), ""]
    return lines + [f"[Selection, additional controls and raw launches]({DIR}/README.md)"]


def checks(root, host):
    result = ["| Height | Client | Original first | Guillotine first | Native frames | Warmup Δ ms | Scored Δ ms | Other Δ ms |",
              "|---:|---|---:|---:|---:|---:|---:|---:|"]
    for n in RUN["BLOCKS"]:
        scores = read(root, host, n)
        for client, label in CLIENTS.items():
            d = compare(scores, client, "control")
            native = ", ".join(map(str, d["native"]))
            result.append(f"| {n:,} | {label} | {d['base_first']:+.2f}% | "
                          f"{d['trial_first']:+.2f}% | {native} | {d['extra_warm']:+.3f} | "
                          f"{d['extra_scored']:+.3f} | {d['extra_other']:+.3f} |")
    return result


if __name__ == "__main__":
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--witnesses", type=Path)
    parser.add_argument("--streams", type=Path)
    args = parser.parse_args()
    if args.witnesses or args.streams:
        require(args.witnesses and args.streams, "both paths are required")
        recheck(ROOT, args.witnesses, args.streams)
    for host, label in HOSTS.items():
        print(f"## {label}\n")
        print("\n".join(table(ROOT, host, {"control": "Original", "provider": "Same provider"})))
        print()
        print("\n".join(checks(ROOT, host)))
        print()
