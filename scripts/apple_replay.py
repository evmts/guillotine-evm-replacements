"""Run the common Geth and ethrex witness drivers on macOS with an independent warmup."""
import hashlib
import json
import os
import random
import runpy
import shutil
import struct
import subprocess
import time
from pathlib import Path

LINUX = runpy.run_path(str(Path(__file__).with_name("linux_witness.py")))
COMMON = LINUX["COMMON"]
require = COMMON["require"]
PANELS = ("ten", *LINUX["PANELS"])
BINARY = ("common156.dylib", "hash156.dylib", "driver157", "adapter157", "stock-probe")


def heights(panel):
    if panel != "ten":
        return (26599886, *LINUX["PANELS"][panel][0])
    return (26599886, 26600107, 26608340, 26608601, 26608602,
            26608672, 26608673, 26608674, 26608787, 26608788, 26608789)


def schedule():
    orders = {p: list(LINUX["schedule"]("sequence" if p == "ten" else p)) for p in PANELS}
    rng = random.Random(239261)
    for rep in range(-1, 12):
        for panel in rng.sample(list(PANELS), len(PANELS)):
            for client, index, arm in orders[panel]:
                if index == rep:
                    yield panel, client, index, arm


def validate(row, data, native):
    panel = row["panel"]
    require(panel in PANELS and row["client"] in LINUX["ARMS"], "unknown test")
    require(row["arm"] in [*LINUX["ARMS"][row["client"]], "verify"], "unknown mode")
    require(row["rep"] < 0 or row["arm"] != "verify", "timed verification")
    require(row["end"] > row["t"] and row["free"] > 1.3 * 2**30, "timing or disk limit")
    require(len(row["load"]) == 2 and all(0 <= x < 200 for x in row["load"]), "busy machine")
    require(row["client"] != "geth" or not row["stderr"], "unexpected Geth output")
    refs = [data["ref"][str(h)] for h in heights(panel)]
    codes = [data["codes"][str(h)] for h in heights(panel)]
    times = COMMON["validate_process"](row, refs, codes, native, stock_hash=False)
    require(sum(times) <= row["end"] - row["t"], "timers exceed wall time")
    return times


def verify(data):
    for name, digest in data["binaries"].items():
        require(hashlib.sha256(Path(name).read_bytes()).hexdigest() == digest, name)
    for n, ref in data["ref"].items():
        for ext in ("block", "json", "rlp"):
            f = Path(f"{n}.{ext}")
            require(hashlib.sha256(f.read_bytes()).hexdigest() == ref["sha256"][ext], f.name)


def idle():
    limit = time.monotonic() + 900
    loads = []
    while time.monotonic() < limit:
        raw = subprocess.check_output(["ps", "-A", "-o", "%cpu="], text=True)
        cpu = round(sum(map(float, raw.split())), 2)
        if 0 <= cpu < 200:
            loads.append(cpu)
            if len(loads) == 2:
                return loads
            time.sleep(0.35)
        else:
            loads.clear()
            time.sleep(1)
    raise TimeoutError("insufficient CPU capacity")


def run(panel, client, rep, arm):
    stock = arm.startswith("stock")
    lib = str(Path("common156.dylib").resolve())
    env = dict(HOME=os.environ["HOME"], PATH=os.environ["PATH"], GOMAXPROCS="2",
               BENCH_MODE="stock" if stock else "guillotine", JIT="1", FUSION="1", BENCH_JIT="1",
               GUILLOTINE_OSAKA_ONLY="1", GUILLOTINE_EVMC=lib, GUILLOTINE_EVMC_LIB=lib)
    if client == "geth":
        modes = dict(stock="off", stockhash="hash", shared="share", verify="verify")
        if arm == "stockhash":
            env["GUILLOTINE_WITNESS_HASH_LIB"] = str(Path("hash156.dylib").resolve())
        if rep < 0:
            env["GUILLOTINE_WITNESS_RECHECK"] = "1"
        cov = Path("coverage.raw").resolve()
        cov.write_bytes(bytes(96))
        env["COVERAGE"] = str(cov)
        cmd = ["./driver157", "--timed"]
        cmd += [f"{h}.{ext}" for h in heights(panel) for ext in ("json", "rlp")]
    else:
        modes = dict(stock="off", shared="retain", verify="audit")
        cmd = ["./stock-probe" if stock else "./adapter157", *map(str, heights(panel))]
    env["GUILLOTINE_WITNESS_CODE"] = modes[arm]
    load = idle()
    free = shutil.disk_usage(".").free
    require(free > 1.3 * 2**30, "low disk")
    t = time.monotonic_ns()
    proc = subprocess.run(cmd, env=env, text=True, capture_output=True, timeout=90)
    end = time.monotonic_ns()
    require(proc.returncode == 0, f"{panel} {client} {arm} failed {proc.stderr[-300:]}")
    row = dict(panel=panel, client=client, rep=rep, arm=arm, load=load, free=free, t=t, end=end,
               blocks=proc.stdout.splitlines(), stderr=proc.stderr.splitlines())
    if client == "geth":
        row["blocks"] = list(map(json.loads, row["blocks"]))
        row["coverage"] = list(struct.unpack("=12Q", cov.read_bytes()))
    return row


def main():
    import sys
    require(os.uname().sysname == "Darwin", "use the specified Apple host")
    require(subprocess.check_output(["sysctl", "-n", "machdep.cpu.brand_string"],
                                    text=True).strip() == "Apple M3 Max", "unexpected processor")
    data = json.loads(Path("inputs.json").read_bytes())
    verify(data)
    pins = {k: v[2] for k, v in LINUX["PANELS"].items()}
    history = Path("samples.jsonl")
    old = history.read_text().splitlines() if history.exists() else []
    with history.open("a") as log:
        for i, key in enumerate(schedule()):
            panel, client, rep, arm = key
            if rep >= 0 and "--qualify" in sys.argv:
                break
            row = json.loads(old[i]) if i < len(old) else run(*key)
            require(tuple(row[k] for k in ("panel", "client", "rep", "arm")) == key, "order")
            if panel == "ten" and client == "ethrex" and rep == -1 and arm == "shared":
                pins[panel] = json.loads(row["stderr"][-1].split(" ", 1)[1])["native"]
                require(type(pins[panel]) is int and pins[panel] > 0, "missing native execution")
            validate(row, data, pins.get(panel))
            if i >= len(old):
                print(json.dumps(row, separators=(",", ":")), file=log, flush=True)
                print(i + 1, *key, row["load"], flush=True)
    verify(data)
    if "--qualify" in sys.argv:
        with open("native.json", "x") as f:
            json.dump(pins, f, sort_keys=True)
    else:
        require(json.loads(Path("native.json").read_bytes()) == pins, "unexpected native frame count")


if __name__ == "__main__":
    main()
