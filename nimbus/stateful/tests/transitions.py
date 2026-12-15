"""Compare stock Nimbus and Guillotine using the timed v0.4.5 transition tool."""
import argparse
import json
import os
from pathlib import Path
import subprocess
import tempfile


# Upstream fixtures replayed with Osaka rules, including a failed delegated call.
# Values are expected receipt status and total frames including system calls.
CASES = {"33": ("0x1", 5), "00-525": ("0x1", 4),
         "00-526": ("0x1", 4), "00-527": ("0x0", 4)}


def invoke(binary, directory, args, mode, library):
    env = dict(os.environ, BENCH_MODE=mode, GUILLOTINE_EVMC=str(library),
               GUILLOTINE_OSAKA_ONLY="1", JIT="1", FUSION="1")
    proc = subprocess.run([binary, *args], env=env, cwd=directory,
                          capture_output=True, text=True)
    if proc.returncode:
        raise RuntimeError(f"{mode} exited {proc.returncode}: {proc.stderr[-1000:]}")
    counters = [json.loads(line.split(" ", 1)[1]) for line in proc.stderr.splitlines()
                if line.startswith("GUILLOTINE_RUN ")]
    if len(counters) != int(mode == "guillotine"):
        raise ValueError(f"{mode} unexpected number of EVMC counter records")
    return json.loads(proc.stdout), counters


def compare(tree, library):
    pin = json.loads((Path(__file__).resolve().parents[1] / "pins.json").read_text())
    revision = pin["nimbus"]["commit"]
    binary = (tree / "tools/t8n/t8n").resolve(strict=True)
    for case, (status, frames) in CASES.items():
        with tempfile.TemporaryDirectory() as tmp:
            args = ["--state.fork", "Osaka", "--output.alloc", "stdout",
                    "--output.result", "stdout"]
            if case != "33":
                args += ["--state.chainid", "7078815900"]
            for kind in ("alloc", "txs", "env"):
                ext = "rlp" if kind == "txs" and case != "33" else "json"
                name = f"{kind}.{ext}"
                source = f"{revision}:tools/t8n/testdata/{case}/{name}"
                data = subprocess.check_output(["git", "-C", tree, "show", source])
                (Path(tmp) / name).write_bytes(data)
                args += ["--input." + kind, name]
            expected, _ = invoke(binary, tmp, args, "stock", library)
            actual, (stats,) = invoke(binary, tmp, args, "guillotine", library)
            result = actual["result"]
            if not actual["alloc"] or actual != expected:
                raise ValueError(f"{case} state or execution result differs from stock")
            if (result.get("rejected") or len(result["receipts"]) != 1 or
                    result["receipts"][0]["status"] != status or not result["stateRoot"]
                    or not result["receiptsRoot"] or not int(result["gasUsed"], 16)):
                raise ValueError(f"{case} missing or unexpected receipt")
            if (stats["frames"] != frames or stats["native"] + stats["interpreted"] != frames
                    or stats["failures"] or stats["compile_failures"] or stats["contention"]):
                raise ValueError(f"{case} incomplete EVMC execution: {stats}")
            print(json.dumps(dict(case=case, status=status, frames=frames,
                                  stateRoot=result["stateRoot"], gasUsed=result["gasUsed"],
                                  receiptsRoot=result["receiptsRoot"])), flush=True)


if __name__ == "__main__":
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("prepared_tree", type=Path)
    parser.add_argument("evmc_library", type=Path)
    options = parser.parse_args()
    compare(options.prepared_tree.resolve(strict=True), options.evmc_library.resolve(strict=True))
