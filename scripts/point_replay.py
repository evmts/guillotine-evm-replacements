"""Measure a shared point verifier separately from swapping the EVM on Apple silicon."""
import argparse
import json
import os
import random
import runpy
import shutil
import struct
import subprocess
import time
from pathlib import Path

APPLE = runpy.run_path(str(Path(__file__).with_name("apple_witness.py")))
R = APPLE["REPLAY"]
require = R["require"]
NATIVE = {"ten": 2325, "sequence": 346, "fresh": 0, "mixed": 514}
CLIENTS = ("geth", "ethrex")
BINS = ("driver241", "native", "guest", "point.dylib", "clean.dylib")
# Control retains the previously published stock drivers with no point hook.
CELLS = {"control": ("stock", None), "native": ("stock", "client"),
         "provider": ("stock", "point"), "vm": ("shared", "client"),
         "combined": ("shared", "point"), "audit": ("verify", "both"),
         "dual": ("stock", "both")}
PAIRS = 10


def schedule():
    for client in CLIENTS:
        for panel in NATIVE:
            for cell in ("dual", "audit", "combined"):
                yield panel, client, -1, cell
    # Odd-size Williams design plus its reverse balances position, pair
    # direction and immediate predecessor for each of the two clients.
    rng = random.Random(241521)
    orders = {}
    for client in CLIENTS:
        labels = rng.sample(["control", "native", "provider", "vm", "combined"], 5)
        shifts = [[labels[(i + k) % 5] for k in (0, 1, 4, 2, 3)] for i in range(5)]
        orders[client] = rng.sample(shifts + [s[::-1] for s in shifts], PAIRS)
    for rep in range(PAIRS):
        for client in rng.sample(CLIENTS, 2):
            for cell in orders[client][rep]:
                yield "ten", client, rep, cell


def check(row, data, expected):
    panel, client, rep, cell = expected
    require([row[k] for k in ("panel", "client", "rep", "cell")] == list(expected), "wrong order")
    arm, mode = CELLS[cell]
    require(row["arm"] == arm and row["exit"] == 0, "failed process or wrong VM")
    proofs = [line for line in row["stderr"] if line.startswith("POINT ")]
    count = int(panel == "ten")
    checked = 0 if mode == "client" else count
    receipt = [] if mode is None else [f"POINT {mode} {count} {checked} {count} 0"]
    require(proofs == receipt, "missing, duplicate or incorrect proof accounting")
    clean = row | {"stderr": [s for s in row["stderr"] if not s.startswith("POINT ")]}
    times = APPLE["check_record"](clean, data, NATIVE[panel])
    return APPLE["metrics"](clean, times)


def run(panel, client, rep, cell):
    arm, mode = CELLS[cell]
    stock = arm == "stock"
    lib = str(Path("clean.dylib").resolve())
    env = dict(HOME=os.environ["HOME"], PATH=os.environ["PATH"], GOMAXPROCS="2",
               BENCH_MODE="stock" if stock else "guillotine", JIT="1", FUSION="1", BENCH_JIT="1",
               GUILLOTINE_OSAKA_ONLY="1", GUILLOTINE_EVMC=lib, GUILLOTINE_EVMC_LIB=lib)
    if mode:
        env["GUILLOTINE_POINT_MODE"] = mode
        env["GUILLOTINE_POINT_LIB"] = str(Path("point.dylib").resolve())
    heights = R["heights"](panel)
    if client == "geth":
        modes = dict(stock="off", shared="share", verify="verify")
        if rep < 0:
            env["GUILLOTINE_WITNESS_RECHECK"] = "1"
        cov = Path("point.coverage").resolve()
        cov.write_bytes(bytes(96))
        env["COVERAGE"] = str(cov)
        cmd = ["./driver241" if mode else "./driver157", "--timed"]
        cmd += [f"{h}.{ext}" for h in heights for ext in ("json", "rlp")]
    else:
        modes = dict(stock="off", shared="retain", verify="audit")
        binary = ("native" if stock else "guest") if mode else "stock-probe"
        cmd = [f"./{binary}", *map(str, heights)]
    env["GUILLOTINE_WITNESS_CODE"] = modes[arm]
    load = R["idle"]()
    free = shutil.disk_usage(".").free
    require(free > 1.3 * 2**30, "low disk")
    t = time.monotonic_ns()
    proc = subprocess.run(cmd, env=env, text=True, capture_output=True, timeout=90)
    end = time.monotonic_ns()
    row = dict(panel=panel, client=client, rep=rep, arm=arm, cell=cell, free=free, load=load,
               exit=proc.returncode, t=t, end=end, blocks=proc.stdout.splitlines(),
               stderr=proc.stderr.splitlines())
    if client == "geth" and not proc.returncode:
        row["blocks"] = list(map(json.loads, row["blocks"]))
        row["coverage"] = list(struct.unpack("=12Q", cov.read_bytes()))
    return row


def verify(data, pins):
    R["verify"](data)
    require({f: APPLE["digest"](Path(f)) for f in BINS} == pins, "unexpected point builds")


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("output", type=Path)
    args = parser.parse_args()
    data = json.loads(Path("inputs.json").read_bytes())
    pins = json.loads(Path("point-builds.json").read_bytes())
    verify(data, pins)
    with args.output.open("x") as out:
        for case in schedule():
            row = run(*case)
            print(json.dumps(row, separators=(",", ":")), file=out, flush=True)
            metrics = check(row, data, case)
            print(*case, round(metrics["scored"] / 1e6, 3), flush=True)
    verify(data, pins)


if __name__ == "__main__":
    main()
