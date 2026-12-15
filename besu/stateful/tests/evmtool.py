"""Compare the installed Besu EVM tool with a real JNI replacement on Osaka."""
import argparse
import json
import os
from pathlib import Path
import subprocess
import tempfile

CASES = {
    "return": "602a5f5260205ff3",
    "write_read": "602a5f555f545f5260205ff3",
    "increment": "5f54600101805f555f5260205ff3",
    "revert_write": "602a5f5560055f5260205ffd",
    "copy_8k": "602a5f526120005ff3",
    "fees": "345f523a6020524a60405260605ff3",  # CALLVALUE, GASPRICE, BLOBBASEFEE
    "hash": "602a5f5260205f205f5260205ff3",
    # Full 256-bit keccak key and 256-bit value (> Long.MAX_VALUE):
    # key = keccak256(0..32); val = SLOAD(key) ^ keccak256(key) + 1; SSTORE(key, val); RETURN(val)
    "wide_storage": "602a5f5260205f208054815f5260205f20186001018091555f5260205ff3",
    # Toggle slot 0 between 0x2a and 0 across repeats to exercise non-zero SSTORE gas refunds:
    "refund_toggle": "5f5415602a02805f555f5260205ff3",
    # Nested CALL + LOG1 + SSTORE: if CALLDATASIZE==0, SSTORE(0,1), LOG1(32B), CALL(self, in=1B), SLOAD(0), RETURN(32B);
    # child (CALLDATASIZE>0): SSTORE(0, SLOAD(0)+7), RETURN(32B).
    "nested_call_log": (
        "36602457"                          # CALLDATASIZE; PUSH1 0x24; JUMPI (child)
        "60015f55"                          # SSTORE(0, 1)
        "60aa60205f a1"                     # LOG1(0, 32, topic=0xaa)
        "60205f60015f5f3062010000f150"      # CALL(gas=65536, self, 0, in=0..1, out=0..32); POP
        "5f545f5260205ff3"                  # MSTORE(0, SLOAD(0)); RETURN(0, 32)
        "5b5f54600701805f555f5260205ff3"    # JUMPDEST: SSTORE(0, SLOAD(0)+7); RETURN(0, 32)
    ).replace(" ", ""),
}


def invoke(java, cp, code, env, options):
    command = [java, "-XX:ActiveProcessorCount=2", "--enable-native-access=ALL-UNNAMED",
               "-cp", cp, "org.hyperledger.besu.evmtool.EvmTool", "--fork=Osaka",
               "--gas=1000000", "--notime", "--repeat=3", "--code=0x" + code, *options]
    raw = subprocess.check_output(command, env=env, text=True)
    # EvmTool prints a revert reason before the JSON result.
    *prefix, line = raw.strip().splitlines()
    result = json.loads(line)
    if prefix and prefix != [result["output"]]:
        raise ValueError("unexpected EvmTool output")
    if result["fork"] != "Osaka" or not result["stateRoot"] or not result["gasUsed"]:
        raise ValueError("incomplete Osaka result")
    return result


def run(dist, tree, library, tmp):
    jdk = Path(os.environ["JAVA_HOME"]) / "bin"
    lib = dist / "lib"
    if not (lib / "besu-evm-26.11.3.jar").is_file():
        raise ValueError("expected Besu 26.11.3 distribution")
    cp = str(lib / "*")
    jni, = tree.glob("libbesu_guillotine.*")
    source = tree / "evm/src/main/java/org/hyperledger/besu/evm"
    sources = [source / f"{name}.java" for name in (
        "EVM", "FullHost", "Coverage", "Totals", "processor/MessageCallProcessor",
        "processor/ContractCreationProcessor")]
    subprocess.run([jdk / "javac", "-proc:none", "-cp", cp, "-d", tmp, *sources], check=True)
    baseline = os.environ.copy()
    for key in ("BESU_TOTALS", "BESU_ENGINE", "BESU_JNI", "COVERAGE", "GUILLOTINE_EVMC_LIB"):
        baseline.pop(key, None)
    for case, code in CASES.items():
        coverage = tmp / (case + ".jsonl")
        options = []
        if case == "fees":
            genesis = tmp / "funded.json"
            genesis.write_text(json.dumps({
                "config": {"chainId": 1, "ethash": {}},
                "gasLimit": "0x1c9c380", "difficulty": "0x1",
                "alloc": {"000000000000000000000000000073656e646572": {"balance": "1000000"}},
            }))
            options = [f"--prestate={genesis}", "--value=37", "--price=42", "--blob-price=19"]
        expected = invoke(jdk / "java", cp, code, baseline, options)
        if case == "fees" and expected["output"] != "0x" + "".join(
                f"{word:064x}" for word in (37, 42, 19)):
            raise ValueError("unexpected fee fixture result")
        env = dict(baseline, BESU_ENGINE="guillotine", BESU_JNI=str(jni),
                   GUILLOTINE_EVMC_LIB=str(library), COVERAGE=str(coverage))
        actual = invoke(jdk / "java", str(tmp) + os.pathsep + cp, code, env, options)
        if actual != expected:
            raise ValueError(f"{case} result differs from stock Besu")
        records = [json.loads(line) for line in coverage.read_text().splitlines()]
        if len(records) != 4:
            raise ValueError(f"{case} expected initial call and three repeats")
        for r in records:
            if (r["engine"] != "guillotine" or r["fork"] != "OSAKA" or
                    r["frames"] != r["evmcFrames"] or r["frames"] < 1 or
                    r["tiers"][0] + r["tiers"][2] != r["frames"] or
                    any(r["tiers"][3:]) or not r["writebackEnabled"] or r["writeback"][8] or
                    r["status"] != ("REVERT" if case == "revert_write" else "CODE_SUCCESS")):
                raise ValueError(f"{case} incomplete EVMC execution")
        if (records[-1]["gas"] - records[-1]["left"] != int(actual["gasUsed"], 16)
                or records[-1]["output"] != actual["output"]):
            raise ValueError(f"{case} coverage disagrees with EvmTool")

        # Also verify timed mode (executeFast + FFM loadWb path) matches stock identically!
        totals_path = tmp / (case + ".totals.json")
        env_timed = dict(baseline, BESU_ENGINE="guillotine", BESU_JNI=str(jni),
                         GUILLOTINE_EVMC_LIB=str(library), BESU_TOTALS=str(totals_path))
        actual_timed = invoke(jdk / "java", str(tmp) + os.pathsep + cp, code, env_timed, options)
        if actual_timed != expected:
            raise ValueError(f"{case} timed-mode result differs from stock Besu")
        tot = json.loads(totals_path.read_text())
        expected_frames = sum(r["frames"] for r in records)
        if (tot["roots"] != 4 or tot["frames"] != expected_frames or
                tot["evmcFrames"] != expected_frames or tot["writeback"][8]):
            raise ValueError(f"{case} timed-mode totals mismatch: {tot}")

        print(json.dumps(dict(case=case, calls=len(records), root=actual["stateRoot"],
                              gas=actual["gasUsed"], status=records[-1]["status"])), flush=True)


if __name__ == "__main__":
    parser = argparse.ArgumentParser(description=__doc__)
    for arg in ("besu_distribution", "prepared_tree", "evmc_library"):
        parser.add_argument(arg, type=Path)
    args = parser.parse_args()
    with tempfile.TemporaryDirectory() as scratch:
        run(args.besu_distribution.resolve(), args.prepared_tree.resolve(),
            args.evmc_library.resolve(strict=True), Path(scratch))
