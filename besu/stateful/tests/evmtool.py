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
    # Exact BESU_INLINE_OUT (16384B) boundary: MSTORE8(0,0xa1), MSTORE8(16383,0xb2), RETURN(0,16384)
    "inline_16k": "60a15f5360b2613fff536140005ff3",
    # Overflow > BESU_INLINE_OUT (20000B): MSTORE8(0,0xc3), MSTORE8(19999,0xd4), RETURN(0,20000)
    "large_20k": "60c35f5360d4614e1f53614e205ff3",
    # REVERT with > BESU_INLINE_OUT (20000B) after SSTORE: rollback + large revert output
    "revert_20k": "602a5f5560e55f5360f6614e1f53614e205ffd",
    # 64B calldata overlap check (io[0..64] vs execute_into_v1 io+16):
    # MSTORE(0, CALLDATALOAD(0) ^ 0x55); MSTORE(32, CALLDATALOAD(32) ^ 0xaa); RETURN(0, 64)
    "calldata_overlap": "5f356055185f5260203560aa1860205260405ff3",
    # Nested lazy tx/block context: parent calls self without reading tx/block; child reads
    # ORIGIN^GASPRICE^NUMBER^TIMESTAMP^CHAINID^BASEFEE^BLOBBASEFEE and returns 32B;
    # parent then reads ORIGIN^CHAINID, stores at mem[32], returns 64B.
    "block_tx_nested": (
        "36601c57"                          # CALLDATASIZE; PUSH1 0x1c; JUMPI (child)
        "60205f60015f5f3062010000f150"      # CALL(gas=65536, self, 0, in=0..1, out=0..32); POP
        "324618602052"                      # MSTORE(32, ORIGIN ^ CHAINID)
        "60405ff3"                          # RETURN(0, 64)
        "5b323a1843184218461848184a185f5260205ff3"  # JUMPDEST(0x1c): MSTORE(0, all tx/block ^); RETURN(0,32)
    ),
    # Exceptional halt (INVALID opcode 0xfe) after SSTORE: verifies rollback + status mapping
    "halt_invalid": "602a5f55fe",
    # STATICCALL SLOAD + forbidden SSTORE: verifies recipient account reuse stays read-only in static frames
    # and is invalidated across child calls.
    "static_sload_sstore": (
        "3680600114603857"                  # if CALLDATASIZE == 1 -> pc 0x38 (static SLOAD)
        "600214604157"                      # if CALLDATASIZE == 2 -> pc 0x41 (static SSTORE -> illegal)
        "60335f55"                          # SSTORE(0, 0x33)
        "60205f60015f3062010000fa602052"    # STATICCALL(self, in=1B, out=0..32); MSTORE(32, ok1)
        "5f5f60025f3062010000fa604052"      # STATICCALL(self, in=2B, out=0..0); MSTORE(64, ok2)
        "5f54606052"                        # MSTORE(96, SLOAD(0))
        "60805ff3"                          # RETURN(0, 128)
        "5b5f545f5260205ff3"                # 0x38: JUMPDEST; MSTORE(0, SLOAD(0)); RETURN(0, 32)
        "5b60995f5500"                      # 0x41: JUMPDEST; SSTORE(0, 0x99); STOP
    ),
}

EXPECTED_STATUS = {
    "revert_write": "REVERT",
    "revert_20k": "REVERT",
    "halt_invalid": "INVALID_OPERATION",
}


def invoke(java, cp, code, env, options, expected_status="CODE_SUCCESS"):
    command = [java, "-XX:ActiveProcessorCount=2", "--enable-native-access=ALL-UNNAMED",
               "-cp", cp, "org.hyperledger.besu.evmtool.EvmTool", "--fork=Osaka",
               "--gas=1000000", "--notime", "--repeat=3", "--code=0x" + code, *options]
    raw = subprocess.check_output(command, env=env, text=True)
    # EvmTool prints a revert reason or exceptional halt reason before the JSON result.
    *prefix, line = raw.strip().splitlines()
    result = json.loads(line)
    if prefix:
        allowed = [result["output"]] if expected_status == "REVERT" else [expected_status]
        if prefix != allowed:
            raise ValueError(f"unexpected EvmTool output prefix={prefix} result={result}")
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
        elif case == "calldata_overlap":
            payload = "".join(f"{(i + 1) & 0xff:02x}" for i in range(64))
            options = [f"--input=0x{payload}"]
        elif case == "block_tx_nested":
            options = ["--price=42", "--blob-price=19"]
        want_status = EXPECTED_STATUS.get(case, "CODE_SUCCESS")
        expected = invoke(jdk / "java", cp, code, baseline, options, want_status)
        if case == "fees" and expected["output"] != "0x" + "".join(
                f"{word:064x}" for word in (37, 42, 19)):
            raise ValueError("unexpected fee fixture result")
        env = dict(baseline, BESU_ENGINE="guillotine", BESU_JNI=str(jni),
                   GUILLOTINE_EVMC_LIB=str(library), COVERAGE=str(coverage))
        actual = invoke(jdk / "java", str(tmp) + os.pathsep + cp, code, env, options, want_status)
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
                    r["status"] != want_status):
                raise ValueError(f"{case} incomplete EVMC execution")
        if (records[-1]["gas"] - records[-1]["left"] != int(actual["gasUsed"], 16)
                or records[-1]["output"] != actual["output"]):
            raise ValueError(f"{case} coverage disagrees with EvmTool")

        # Also verify timed mode (executeFast + FFM loadWb path) matches stock identically!
        totals_path = tmp / (case + ".totals.json")
        env_timed = dict(baseline, BESU_ENGINE="guillotine", BESU_JNI=str(jni),
                         GUILLOTINE_EVMC_LIB=str(library), BESU_TOTALS=str(totals_path))
        actual_timed = invoke(jdk / "java", str(tmp) + os.pathsep + cp, code, env_timed, options, want_status)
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
