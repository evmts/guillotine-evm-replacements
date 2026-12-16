"""Run and audit the three pure upstream cases in four independent CLRs."""
import argparse
import hashlib
import json
import math
import os
from pathlib import Path
import re
from statistics import median
import subprocess
import sys

HERE = Path(__file__).resolve().parent
REFERENCE = json.loads((HERE.parent / "upstream-parity.json").read_text())
ORDER = ("Nethermind", "Guillotine", "Guillotine", "Nethermind")
TIERS = r"Hosted frames native=(\d+) interpreted=(\d+) compiled=(\d+)"
COVERAGE = r"Guillotine coverage (\w+): (\d+)/(\d+) selected frames"


def require(condition, message):
    if not condition:
        raise ValueError(message)


def frames(log, name, total):
    (case, done, requested), = re.findall(COVERAGE, log)
    stats, = re.findall(TIERS, log)
    native, interpreted, compiled = map(int, stats)
    require(case == name and int(done) == int(requested) == total == native + interpreted,
            f"{name}: incomplete frame coverage")
    require(native > 0 and compiled > 0, f"{name}: no native execution")
    return dict(native=native, interpreted=interpreted, compiled=compiled)


def verify(text):
    verified = {}
    for record in text.split("Verified ")[:-1]:
        # Counters are emitted during Cleanup, just before the receipt.
        name, = re.findall(r"Guillotine coverage (\w+):", record)
        require(name in REFERENCE and name not in verified, f"unexpected case {name}")
        verified[name] = frames(record, name, REFERENCE[name]["verified_frames"])
    receipts = re.findall(r"^Verified (\w+): (.+)$", text, re.M)
    require(list(verified) == [name for name, _ in receipts] and verified.keys() == REFERENCE.keys(),
            "missing or misordered receipts")
    for name, raw in receipts:
        require(json.loads(raw) == REFERENCE[name]["receipt"], f"{name}: receipt mismatch")
    return verified


def sample(log, bench, case, engine, warm):
    params = f"Chain={case}&Cancelable=False&Engine={engine}"
    require(bench["Parameters"] == params and params.replace("&", ", ") in log.splitlines()[0],
            f"wrong benchmark {params}")
    actual = [x for x in bench["Measurements"]
              if x["IterationMode"] == "Workload" and x["IterationStage"] == "Actual"]
    require([x["IterationIndex"] for x in actual] == list(range(1, 9)), "incomplete samples")
    logged = re.findall(r"^WorkloadActual\s+\d+: (\d+) op, ([0-9.]+) ns", log, re.M)
    require(len(logged) == len(actual), "missing workload log")
    divisor = REFERENCE[case]["receipt"]["opcodes"]
    times = []
    for x, (count, ns) in zip(actual, logged):
        ops, elapsed = x["Operations"], x["Nanoseconds"]
        require(ops == int(count) and ops > 0 and ops % divisor == 0 and
                math.isfinite(elapsed) and elapsed > 0 and abs(float(ns) - elapsed) <= 0.0051,
                f"{case}: invalid sample")
        times.append(elapsed / ops)
    result = dict(engine=engine, raw_ns_per_opcode=times, median_ns_per_opcode=median(times))
    if engine == "Guillotine":
        # The GC diagnostic executes one extra workload after measurement.
        counts = re.findall(r"^Workload(?:Actual|Pilot|Warmup|Jitting)\s+\d+: (\d+) op", log, re.M)
        gc, = re.findall(r"^// GC: .* (\d+)\s*$", log, re.M)
        operations = [int(x) for x in counts + [gc]]
        require(all(n > 0 and n % divisor == 0 for n in operations), "bad normalization")
        total = REFERENCE[case]["verified_frames"] + sum(operations) // divisor
        result.update(frames(log, case, total))
        require(result["interpreted"] == warm["interpreted"], f"{case}: unexpected cold frames")
    else:
        require("Hosted frames" not in log and "Guillotine coverage" not in log, "mixed engines")
    return result


def score(root):
    warm = verify((root / "verify.log").read_text())
    rows = {name: [] for name in REFERENCE}
    for idx, engine in enumerate(ORDER, 1):
        logs = (root / f"{idx}.log").read_text().split("// Benchmark: ")[1:]
        report, = (root / str(idx) / "results").glob("*.json")
        benches = json.loads(report.read_text())["Benchmarks"]
        require(len(benches) == len(logs) == len(rows), "missing benchmarks")
        for name in rows:
            log, = [x for x in logs if f"[Chain={name}," in x.splitlines()[0]]
            bench, = [b for b in benches if b["Parameters"].startswith(f"Chain={name}&")]
            rows[name].append(sample(log, bench, name, engine, warm[name]))
    result = {}
    for name, samples in rows.items():
        a, b, c, d = (x["median_ns_per_opcode"] for x in samples)
        result[name] = dict(samples=samples, paired_speedups=[a / b, d / c])
    return result


def run(root):
    root.mkdir()
    build = Path(os.environ["BENCH_BUILD_DIR"])
    dll = HERE / "bin/Release/net11.0/OfficialBench.dll"
    suffix = "dylib" if sys.platform == "darwin" else "so"
    paths = [dll, build / "OpcodeChainBenchmarks.cs", build / f"native/libpure_evm.{suffix}",
             Path(os.environ["GUILLOTINE_EVMC_LIB"])]

    # System Python on macOS strips DYLD_* on startup. Set the search path
    # directly on each child so it loads the same native artifacts we pin.
    env = os.environ.copy()
    key = "DYLD_LIBRARY_PATH" if sys.platform == "darwin" else "LD_LIBRARY_PATH"
    env[key] = os.pathsep.join([str(paths[2].parent), str(paths[3].parent)] +
                               ([env[key]] if env.get(key) else []))

    def pins():
        return {str(p): hashlib.sha256(p.read_bytes()).hexdigest() for p in paths}

    before = pins()
    (root / "pins.json").write_text(json.dumps(before, indent=2) + "\n")

    def invoke(label, *args):
        require(pins() == before, "inputs changed")
        with (root / f"{label}.log").open("w") as out:
            subprocess.run(["dotnet", str(dll), *args], env=env, stdout=out,
                           stderr=subprocess.STDOUT, check=True)

    invoke("verify", "--verify")
    verify((root / "verify.log").read_text())
    for idx, engine in enumerate(ORDER, 1):
        invoke(idx, "--filter", f'*OpcodeChainBenchmarks*Engine: "{engine}"*',
               "--exporters", "json", "--artifacts", str(root / str(idx)),
               "--warmupCount", "4", "--iterationCount", "8", "--iterationTime", "250",
               "--launchCount", "1")
    require(pins() == before, "inputs changed")


if __name__ == "__main__":
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("output", type=Path)
    parser.add_argument("--recheck", action="store_true")
    args = parser.parse_args()
    directory = args.output.resolve()
    if not args.recheck:
        run(directory)
    scores = score(directory)
    if not args.recheck:
        (directory / "summary.json").write_text(json.dumps(scores, indent=2) + "\n")
    for chain, row in scores.items():
        print(chain, *(f"{ratio:.3f}x" for ratio in row["paired_speedups"]))
