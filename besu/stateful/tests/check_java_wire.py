#!/usr/bin/env python3
"""Mechanically cross-check Besu FullHost.java <-> host.c wire layout, JNI signatures,
fail-closed guards, and (optionally) inject.py against upstream Besu 26.11.3 sources."""
from pathlib import Path
import re
import shutil
import subprocess
import sys
import tempfile


def main():
    here = Path(sys.argv[1])
    upstream_dir = Path(sys.argv[2]) if len(sys.argv) > 2 and sys.argv[2] else None

    host_c = (here / "host.c").read_text()
    full_java = (here / "FullHost.java").read_text()
    cov_java = (here / "Coverage.java").read_text()
    inj_py = (here / "inject.py").read_text()

    # 1. Fail-closed & hygiene guards in C
    for req in (
        "check_guillotine_worker(worker_library, vm)",
        "guillotine_evmc_nonllvm_v1",
        "guillotine_evmc_memory_limit_v1",
        "100ULL * 1024 * 1024",
        "if (batching) abort();",
        "cold_vm_thread",
        "GUILLOTINE_OSAKA_ONLY",
        "GUILLOTINE_NO_KECCAK_CACHE",
    ):
        assert req in host_c, f"Missing guard in host.c: {req}"
    assert "GetByteArrayElements" not in host_c, "host.c must never call GetByteArrayElements"

    # 2. Exact JNI method signatures C <-> Java
    for sig in (
        'private static native boolean hasExecuteInto();',
        'private static native void bindUpcalls(long loadWbAddr, long dispatchIoAddr);',
        'private native long executeFast(long gas, long packedMeta);',
        'private native byte[] takeLargeOutput();',
        'private native byte[] executePacked(byte[] largeCode, int inlineCodeLen,',
        'private long dispatchIO(int op, int arg1, long arg2)',
        'private long loadWb(long smallKey)',
        'private static long loadWbUpcall(long smallKey)',
        'private static long dispatchIoUpcall(int op, int arg1, long arg2)',
        'private void emitLogLarge(byte[] data, int topicsCount, int wbCount)',
        'private byte[] childCall(byte[] largeInput, int inlineInputLen, long gas, int wbCount)',
    ):
        assert sig in full_java, f"Missing Java signature: {sig}"

    for c_sig in (
        'GetMethodID(e, cls, "dispatchIO", "(IIJ)J")',
        'GetMethodID(e, cls, "loadWb", "(J)J")',
        'GetMethodID(e, cls, "emitLogLarge", "([BII)V")',
        'GetMethodID(e, cls, "childCall", "([BIJI)[B")',
    ):
        assert c_sig in host_c, f"Missing C JNI lookup: {c_sig}"

    assert "Java_org_hyperledger_besu_evm_FullHost_hasExecuteInto(" in host_c
    assert "Java_org_hyperledger_besu_evm_FullHost_bindUpcalls(" in host_c
    assert "Java_org_hyperledger_besu_evm_FullHost_executeFast(" in host_c
    assert "guillotine_evmc_execute_into_v1" in host_c
    assert "Java_org_hyperledger_besu_evm_FullHost_takeLargeOutput(" in host_c
    assert "Java_org_hyperledger_besu_evm_FullHost_executePacked(" in host_c
    assert "int IO_CAP = 32768;" in full_java
    assert "#define BESU_IO_MIN_CAP 32768" in host_c
    assert "int WB_CAP = 8192;" in full_java
    assert "#define BESU_WB_MIN_CAP 8192" in host_c
    assert "int HDR0_CAP = 96;" in full_java
    assert "#define BESU_HDR0_CAP 96" in host_c
    assert "int CODE0_CAP = 24576;" in full_java
    assert "#define BESU_CODE0_CAP 24576" in host_c
    assert "int INLINE_CODE_CAP = 24576;" in full_java
    assert "#define BESU_INLINE_CODE 24576" in host_c
    assert "int INLINE_OUT_CAP = 16384;" in full_java
    assert "#define BESU_INLINE_OUT 16384" in host_c
    assert "int CHILD_INLINE_OUT_CAP = 512;" in full_java
    assert "#define BESU_CHILD_INLINE_OUT 512" in host_c
    assert "arena.slice(IO_CAP, WB_CAP)" in full_java
    assert "arena.slice(IO_CAP + WB_CAP, HDR0_CAP)" in full_java
    assert "arena.slice(IO_CAP + WB_CAP + HDR0_CAP, CODE0_CAP)" in full_java
    assert "arena.slice(ARENA_FIXED, txCapacity)" in full_java

    # 3. Direct-buffer byte offset parity (io + wb + hdr0 + code0)
    for stmt in (
        "hdr0.put(0, bytes(rec), 0, 20);",
        "hdr0.put(20, bytes(snd), 0, 20);",
        "hdr0.put(40, bytes(ctr), 0, 20);",
        "putWei32(hdr0, 60, val);",
        "code0.put(0, exact(codeObj.getBytes()), 0, codeLen);",
        "io.put(20, bytes(f.getSenderAddress()), 0, 20);",
        "io.put(40, bytes(f.getContractAddress()), 0, 20);",
        "putWei32(io, 60, f.getApparentValue());",
        "io.put(92, exact(inputBytes), 0, inSize);",
        "io.put(92 + inlineInOff, exact(codeBytes), 0, codeLen);",
        "res = executeFast(gas, meta);",
        "long res = h.executeFast(gas, meta);",
        "int status = (int) io.getLong(0);",
        "long left = io.getLong(8);",
        "long refund = io.getLong(16);",
        "long stackPtr = io.getLong(24);",
        "long cacheState = io.getLong(32);",
        "int outLen = (int) io.getLong(40);",
        "int wbPending = (int) io.getLong(48);",
        "io.get(off, inlineOut, 0, outLen);",
        "readInlineOut(s.io, 16, outLen);",
        "io.get(56, inlineOut, 0, outLen);",
        "io.putInt(0, status);",
        "io.putLong(4, child.getRemainingGas());",
        "io.put(12, bytes(childRecipient), 0, 20);",
        "io.putInt(32, output.length);",
        "io.put(36, output, 0, output.length);",
        "applyWriteback(wbPending);",
        "int wbCount = arg1 >>> 8;",
        "Code cached = evm.peekCachedCode(ac.getCodeHash());",
        "io.put(8, exact(cb), 0, 23);",
    ):
        assert stmt in full_java, f"Missing Java wire statement: {stmt}"

    for guard in (
        "Direct storage callback in write-back mode",
        "Stale write-back",
        "Incorrect storage context",
        "Invalid write-back context",
        "Unsupported frame entry or operation tracer",
    ):
        assert guard in full_java, f"Missing Java guard: {guard}"

    assert "Totals.timed?null:new long[18]" in cov_java
    assert "peekCachedCode" in inj_py

    # 4. Fairness: no hardcoded benchmark block numbers or prewarming hooks
    for p in (here / "host.c", here / "FullHost.java", here / "Coverage.java", here / "Totals.java", here / "inject.py"):
        txt = p.read_text()
        assert not re.search(r"26608\d\d\d|26607\d\d\d", txt), f"Block number found in {p}"
        assert "prewarm" not in txt.lower(), f"Prewarm reference found in {p}"

    # 5. Optional upstream Besu 26.11.3 injection check when upstream files are provided
    if upstream_dir:
        with tempfile.TemporaryDirectory() as tmp:
            td = Path(tmp)
            for name in ("EVM.java", "MessageCallProcessor.java", "ContractCreationProcessor.java"):
                source = upstream_dir / name
                if name != "EVM.java" and not source.is_file():
                    source = upstream_dir / "processor" / name
                shutil.copy2(source, td / name)
            subprocess.run([sys.executable, "-E", str(here / "inject.py"), str(td)], check=True)
            evm = (td / "EVM.java").read_text()
            mcp = (td / "MessageCallProcessor.java").read_text()
            ccp = (td / "ContractCreationProcessor.java").read_text()
            assert "Code peekCachedCode(final Hash codeHash)" in evm
            assert 'case "CANCUN" -> 12;' in evm
            assert 'case "PRAGUE" -> 13;' in evm
            assert 'case "OSAKA" -> 14;' in evm
            assert "frame.getDepth() > 0 && evm.delegatedFrame(frame)" in mcp
            assert "if (evm.fullMessage == null) evm.fullMessage = this;" in mcp
            assert "if (evm.fullCreation == null) evm.fullCreation = this;" in ccp
        print("  OK Besu 26.11.3 inject.py verified against upstream Java sources")

    print("  OK Besu C <-> Java wire offsets, JNI signatures, and fairness guards verified")


if __name__ == "__main__":
    main()
