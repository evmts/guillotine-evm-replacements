# Besu Stateful Guillotine Integration (`26.11.3`)

Reproducible full-node stateful integration of Guillotine (`evmts/guillotine` pinned at
`d2462d8c634f966bce325cf2b49dcff12a3a80f7`, built with [`../../evmc/stateful/prepare.sh`](../../evmc/stateful/README.md))
into `besu-eth/besu` (`26.11.3`, commit `88978bb4849f97fc0413636d243bbbe0b90c47f1`)
via EVMC v12 + batched write-back (`writeback_v1`).

## Provenance

- `host.c` is evolved from the verified Osaka-era `besu/verified-host.c` JNI bridge
  (retaining `worker.h`, `profile_v1`, `nonllvm`, `memory_limit == 100 MiB`,
  `keccak_cache_entries == 131072`, and fail-closed startup guards).
- `inject.py` targets verified upstream Besu 26.11.3 `EVM.java`,
  `MessageCallProcessor.java`, and `ContractCreationProcessor.java`.
- Provenance caveat: the historical Java files in the local host-audit archive were
  from the Prague era (`EvmSpecVersion.PRAGUE`); `FullHost.java`, `Coverage.java`,
  `Totals.java`, and `inject.py` here are updated for Cancun (`12`), Prague (`13`),
  and Osaka (`14`) with optional `GUILLOTINE_OSAKA_ONLY=1` and require OpenJDK 25
  compilation and qualification on the Linux build host.

## Improvements Over the Historical Verified JNI Host

1. **One direct buffer per thread and cached JNI IDs**
   The root call resolves one address and capacity for 8192 bytes of I/O, 8192 bytes
   of write-back data and a variable-length transaction context. Only a root can grow
   the buffer. Children reuse its native pointers. Rebuild Java and JNI together
   because the entry point changed to `executePacked`.

   The host looks up `dispatchIO`, `emitLogLarge`, `childCall`, and `IllegalStateException` once
   per process (eliminating ~3.17M `GetObjectClass`+`GetMethodID` calls and nested local
   ref leaks) and replaces per-callback `NewByteArray` churn (~25M allocations / 1,000 blocks)
   with primitive `dispatchIO(int, int, long)` calls.
2. **Coalesced write-back flushes (write-back region)**: Buffers `apply_wb` batches (`1..64` records)
   in C and piggybacks them directly onto the immediately following `childCall`, `emit`
   (`LOG0..LOG4`), or `executePacked()` frame return — eliminating standalone `apply_wb` JNI
   boundary crossings (~840k+ per 1,000 blocks) while flushing immediately before any other
   host callback or second batch.
3. **RAM-only `WARM` (`access_account`) code-size & EIP-7702 23-byte hint collapse**:
   `EVM.peekCachedCode` checks `jumpDestOnlyCodeCache` strictly in RAM (zero DB reads) so
   `codesize` and 23-byte EIP-7702 `copycode(0, 23)` resolve directly in C without extra
   JNI crossings, invalidated immediately on `child()` and `destroy()`.
4. **Inline frame input (`<= 4096 B`), inline output (`<= 512 B`), depth>0 buffer pointer reuse,
   and pooled 24 KiB code slabs**: Eliminates all `GetByteArrayElements` G1GC pins/copies,
   eliminates `GetDirectBufferAddress` on nested frames (`depth > 0`), and eliminates
   `NewByteArray` on typical child calls and frame returns.
5. **LIFO `evmc_vm` pool (`cold_vm_thread` guard)**: Shares compiled Tier 2 native caches
   across Besu's parallel JVM worker threads (reducing compilation fragmentation across
   worker pool churn while preserving `check_guillotine_worker()` `cold() == 0`).
6. **Lean `Coverage.java` & fast word/recipient checks**: Reuses per-thread `Coverage` in
   timed mode, skips `new long[18]` when timed, lazily allocates `delegatedFrames`, uses
   3-load recipient comparison (`equalsRecipient`), 4-long zero-word fast path (`putZero32`),
   and SIMD `Arrays.equals` via a reusable 32-byte scratch array in `equalsWord32`.

## Build & Verify

### Local C + Real-DSO & Wire-Parity Verification

```bash
besu/stateful/verify.sh /path/to/libguillotine_evmc.{so,dylib}
# Optional UBSan pass:
EXTRA_CFLAGS="-fsanitize=undefined -fno-sanitize-recover=all" \
    besu/stateful/verify.sh /path/to/libguillotine_evmc.{so,dylib}
```

### JVM comparison and full build (OpenJDK 25 + Besu 26.11.3)

Use a Git clone containing the pinned commit. Set `BESU_DIST` to the
unmodified Besu 26.11.3 binary distribution containing `lib/`, and
`EVMC_LIB` to the stateful shared library. The comparison compiles the
modified classes in a temporary directory. It runs stock EvmTool and the
JNI replacement in separate JVMs and compares the complete final JSON
results, including gas, output and state root. Each case also checks
all four replacement calls for EVMC coverage. These are synthetic
correctness checks and do not establish node performance.

```bash
out=$(mktemp -d)
export JAVA_HOME=/path/to/jdk-25
besu/stateful/prepare.sh /path/to/besu-26.11.3 "$out/besu"
python3 besu/stateful/tests/evmtool.py "$BESU_DIST" "$out/besu" "$EVMC_LIB"
(cd "$out/besu" && ./gradlew --max-workers=2 :evm:jar installDist -x test)
```

Runtime controls: `BESU_ENGINE=guillotine`, `BESU_JNI=/path/to/libbesu_guillotine.so`,
`GUILLOTINE_EVMC_LIB=/path/to/libguillotine_evmc.so`, `GUILLOTINE_OSAKA_ONLY=1` (strict
Osaka), `BESU_TOTALS=/path/to/totals.json` (timed mode), or `COVERAGE=/path/to/cov.jsonl`
(audit mode).
