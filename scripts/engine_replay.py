"""Balanced three-way Apple witness experiment over the frozen M3 driver suite."""
import argparse
import itertools
import json
import os
from pathlib import Path
import random
import runpy
import subprocess

AUDIT = runpy.run_path(str(Path(__file__).with_name("apple_witness.py")))
REPLAY = AUDIT["REPLAY"]
require = AUDIT["require"]
CLIENTS = ("geth", "ethrex")
TIMED = ("ten", "sequence")
ARMS = ("stock", "previous", "current")
LIB = "common156.dylib"


def schedule():
    for panel, client in itertools.product(REPLAY["PANELS"], CLIENTS):
        for arm, mode in (("stock", "stock"), ("previous", "verify"), ("current", "verify"),
                          ("previous", "shared"), ("current", "shared")):
            yield panel, client, -1, arm, mode
    rng = random.Random(240261)
    sets = list(itertools.product(TIMED, CLIENTS))
    orders = list(itertools.permutations(ARMS))
    for cycle in range(2):
        permutations = {pair: rng.sample(orders, len(orders)) for pair in sets}
        for offset in range(len(orders)):
            for panel, client in rng.sample(sets, len(sets)):
                for arm in permutations[panel, client][offset]:
                    yield panel, client, cycle * 6 + offset, arm, "stock" if arm == "stock" else "shared"


def native_counts(row):
    if row["client"] == "geth":
        return row["blocks"][-1]["stats"]["native"]
    return json.loads(row["stderr"][-1].split(" ", 1)[1])["native"]


class Check:
    def __init__(self, data, candidate, previous):
        require(len(candidate) == 64 and bytes.fromhex(candidate).hex() == candidate, "bad VM hash")
        self.vm = dict(previous=data["binaries"][LIB], current=candidate, stock=data["binaries"][LIB])
        require(self.vm["previous"] != candidate, "identical engines")
        self.data = data
        self.pins = {("ethrex", p, "previous"): n for p, n in previous.items()}
        self.end = 0
        self.scores = {}

    def record(self, key, item):
        panel, client, rep, arm, mode = key
        row = item["row"]
        require((row["panel"], row["client"], row["rep"], item["arm"], row["arm"]) == key,
                "wrong order or mode")
        require(item["sha256"] == self.vm[arm], "changed VM")
        require(row["t"] >= self.end, "overlapping processes")
        self.end = row["end"]
        pin = (client, panel, arm)
        if client == "ethrex" and mode == "verify":
            count = native_counts(row)
            require(type(count) is int and count >= 0, "bad native count")
            if panel == "ten":
                require(count > 0, "no native execution")
            self.pins.setdefault(pin, count)
        times = AUDIT["check_record"](row, self.data, self.pins.get(pin))
        # Geth distributes frames between execution contexts. The audited
        # coverage bank is fixed, but the number of JIT hits may vary.
        if mode != "stock" and panel == "ten":
            require(native_counts(row) > 0, "no native execution")
        if rep >= 0:
            self.scores[panel, client, rep, arm] = AUDIT["metrics"](row, times)


def audit(lines, data, candidate, previous):
    keys = list(schedule())
    require(len(lines) == len(keys), "incomplete experiment")
    check = Check(data, candidate, previous)
    for key, line in zip(keys, lines):
        check.record(key, json.loads(line))
    return check.scores


def measure(data, candidate, previous, qualify):
    require(os.uname().sysname == "Darwin" and
            subprocess.check_output(["sysctl", "-n", "machdep.cpu.brand_string"],
                                    text=True).strip() == "Apple M3 Max", "unexpected host")
    check = Check(data, candidate, previous)
    root = Path.cwd()
    for arm in ARMS:
        os.chdir(root / arm)
        REPLAY["verify"](dict(data, binaries=data["binaries"] | {LIB: check.vm[arm]}))
    os.chdir(root)
    path = root / "samples.jsonl"
    with path.open("x") as dest:
        for i, key in enumerate(schedule()):
            panel, client, rep, arm, mode = key
            if qualify and rep >= 0:
                return
            os.chdir(root / arm)
            digest = AUDIT["digest"](Path(LIB))
            require(digest == check.vm[arm], "VM changed before launch")
            row = REPLAY["run"](panel, client, rep, mode)
            item = dict(arm=arm, sha256=digest, row=row)
            print(json.dumps(item, separators=(",", ":")), file=dest, flush=True)
            require(AUDIT["digest"](Path(LIB)) == digest, "VM changed while running")
            print(i + 1, *key, row["load"], flush=True)
            check.record(key, item)
    os.chdir(root)


if __name__ == "__main__":
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("candidate", help="SHA-256 of the new witness library")
    parser.add_argument("--qualify", action="store_true")
    args = parser.parse_args()
    measure(json.loads(Path("inputs.json").read_text()), args.candidate,
            json.loads(Path("native.json").read_text()), args.qualify)
