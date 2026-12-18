"""Test the frozen point study drivers on two unmeasured, light Osaka blocks."""
import argparse
import itertools
import json
from pathlib import Path
import random
import runpy

POINT = runpy.run_path(str(Path(__file__).with_name("point_replay.py")))
A = POINT["APPLE"]
R = POINT["R"]
C = R["COMMON"]
require = POINT["require"]
WARM = 26599886
BLOCKS = {26608745: (47, 2308058), 26609014: (51, 2941406)}
CLIENTS = ("geth", "ethrex")
CELLS = ("control", "provider", "combined")
PAIRS = 24
SEED = 242521
# Register new scheduling inputs in this isolated runner only. Existing
# panels and the driver binaries do not change. Only the launcher uses this.
for number in BLOCKS:
    R["LINUX"]["PANELS"][str(number)] = ((number,), (), None)


def order(number):
    require(number in BLOCKS, "unknown block")
    rng = random.Random(SEED + number)
    for client in CLIENTS:
        for cell in ("control", "dual", "audit", "provider", "combined"):
            yield str(number), client, -1, cell
    choices = list(itertools.permutations(CELLS)) * 4
    groups = [(number, client) for client in CLIENTS]
    runs = {key: rng.sample(choices, PAIRS) for key in groups}
    for rep in range(PAIRS):
        for n, client in rng.sample(groups, len(groups)):
            for cell in runs[n, client][rep]:
                yield str(n), client, rep, cell


def validate(row, data, expected):
    panel, client, rep, cell = expected
    require(tuple(row[k] for k in ("panel", "client", "rep", "cell")) == expected, "wrong run")
    require(type(row["exit"]) is int and row["exit"] == 0, "failed driver")
    arm, mode = POINT["CELLS"][cell]
    require(row["arm"] == arm and type(row["rep"]) is int, "wrong engine")
    require(all(type(row[k]) is int and row[k] >= 0 for k in ("t", "end", "free")), "bad clocks")
    require(row["free"] > 1.3 * 2**30, "low disk")
    require(len(row["load"]) == 2 and all(type(x) in (int, float) and 0 <= x < 200
                                         for x in row["load"]), "busy host")
    tags = [s for s in row["stderr"] if s.startswith("POINT ")]
    require(tags == ([] if mode is None else [f"POINT {mode} 0 0 0 0"]), "unexpected point work")
    clean = row | {"stderr": [s for s in row["stderr"] if s not in tags]}
    if client == "geth":
        require(not clean["stderr"] and all(type(v) is int for v in row["coverage"]), "bad Geth log")
        for b in row["blocks"]:
            require(all(type(b["timing"][k]) is int for k in ("Create", "process_ns", "validate_ns",
                                                              "Done", "Count", "Whole")), "bad timer")
    elif arm != "stock":
        require(clean["stderr"] and clean["stderr"][-1].startswith("GUILLOTINE_RUN "), "missing stats")
        stats = json.loads(clean["stderr"][-1].split(" ", 1)[1])
        require(all(type(x) is int and x >= 0 for x in stats.values()), "bad counters")
    keys = (str(WARM), panel)
    refs = [data["ref"][key] for key in keys]
    codes = [data["codes"][key] for key in keys]
    times = C["validate_process"](clean, refs, codes, data["native"][panel], stock_hash=False)
    require(sum(times) <= row["end"] - row["t"], "invalid process time")
    result = A["metrics"](clean, times)
    if arm != "stock":
        result["native"] = row["blocks"][-1]["stats"]["native"] if client == "geth" else stats["native"]
    return result


def verify(data, pins, number):
    require(set(data["ref"]) == {str(WARM), str(number)}, "wrong heights")
    ref = data["ref"][str(number)]
    require(ref["number"] == number and (ref["transactions"], ref["gasUsed"]) == BLOCKS[number],
            "wrong block")
    POINT["verify"](data, pins)


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("height", type=int, choices=BLOCKS)
    parser.add_argument("output", type=Path)
    args = parser.parse_args()
    data = json.loads(Path(f"{args.height}-inputs.json").read_bytes())
    pins = json.loads(Path("point-builds.json").read_bytes())
    verify(data, pins, args.height)
    with args.output.open("x") as log:
        for case in order(args.height):
            row = POINT["run"](*case)
            print(json.dumps(row, separators=(",", ":")), file=log, flush=True)
            stats = validate(row, data, case)
            print(*case, stats["scored"], flush=True)
    verify(data, pins, args.height)


if __name__ == "__main__":
    main()
