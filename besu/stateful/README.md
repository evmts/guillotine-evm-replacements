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

1. **One direct buffer per thread, cached JNI IDs, and zero-alloc `executeFast`**
   The root call binds one thread-local direct arena once (`32768 B io` + `8192 B wb` +
   `96 B hdr0` + `24576 B code0` + variable `tx`) and caches its native address/capacity in
   a consolidated `_Thread_local ThreadState`. Subsequent timed frames enter the 2-arg
   primitive JNI `executeFast(long gas, long packedMeta)` (with `Reference.reachabilityFence`
   on the arena) without `GetDirectBufferAddress`, `GetArrayLength`, or `GetByteArrayRegion`,
   reusing dirty-checked `hdr0`/`code0`/`tx` slices and a cached root `evmc_message`
   (`HDR_DIRTY` bit) and packing common success results (`gasUsed`, `outLen`, `wbCode`,
   `cacheState`) directly into a non-negative `jlong` return. Rebuild Java and JNI together.

   The host looks up `dispatchIO`, `loadWb`, `emitLogLarge`, `childCall`, and
   `IllegalStateException` once per process (eliminating `GetObjectClass`+`GetMethodID`
   churn and nested local ref leaks), lazily binds separate JDK 25 FFM `Linker.upcallStub`
   entrypoints (`bindUpcalls`) on the first `loadWb` or `dispatchIO` call (zero FFM startup
   overhead on pure calls, transparent JNI fallback when unbound) with C-side exception
   poisoning (`-1` / `INT64_MIN` -> `java_error`), and resolves the mutable recipient
   account once in `loadWbCore` for non-static frames (preserving read-only `get()` for
   `STATICCALL` and eliminating duplicate `WorldUpdater` map lookups on write-back).
2. **Coalesced write-back flushes + single-slot fast write-back (`wbCode == 127`)**: Buffers
   `apply_wb` batches (`1..64` records) in C and piggybacks them onto `childCall`, `emit`
   (`LOG0..LOG4`), or frame return. When a single pending write matches the frame's verified
   `recipient`, `last_wb_key`, and `last_wb_cur` with a 63-bit value, `executeFast` stages the
   new `long` at `io[0..7]` and skips redundant `wb` buffer reads and duplicate `getStorageValue`
   lookups while keeping full validation for all other writes.
3. **RAM-only `WARM` (`access_account`) code-size & EIP-7702 23-byte hint collapse**:
   `EVM.peekCachedCode` checks `jumpDestOnlyCodeCache` strictly in RAM (zero DB reads) so
   `codesize` and 23-byte EIP-7702 `copycode(0, 23)` resolve directly in C without extra
   JNI crossings, invalidated immediately on `child()` and `destroy()`.
4. **Optional `guillotine_evmc_execute_into_v1`, lazy `tx` context, inline buffers, and
   `Word32` 32B returns**: Dynamically binds `guillotine_evmc_execute_into_v1` via optional
   `dlsym` (falling back transparently to `vm->execute` on older DSOs) to write outputs
   `<= 16384 B` directly into `io + 16` (`executeFast`) or `io + 56` (`executePacked`) with
   `r.release == NULL`, eliminating Guillotine's per-call output heap allocation/free and
   C-side inline copies while preserving disjoint input/code buffers, nested reentry,
   write-back flushes, and `> 16384 B` heap overflow fallback. When `execute_into_v1` is
   present, `executeFast` also defers `tx`/block context staging (`BESU_FAST_LAZY_TX_BIT`)
   until Guillotine lazily requests `host.context()` (once per root via `dispatchIO(18)`).
   32-byte little-endian outputs wrap the four aligned `LongBuffer` words directly in an
   immutable `FullHost.Word32` (`Bytes32`) without intermediate `byte[32]` unpacking.
   Inline input (`<= 4096 B`), inline code (`<= 24576 B`), depth>0 buffer reuse, and pooled
   24 KiB code slabs eliminate all `GetByteArrayElements` G1GC pins/copies and steady-state
   `GetDirectBufferAddress` calls.
5. **Lock-free `hot_vm` front slot + LIFO `evmc_vm` pool (`cold_vm_thread` guard)**: Uses a
   cache-line-isolated `_Alignas(128)` atomic `hot_vm` slot backed by the LIFO pool to share
   compiled Tier 2 native caches across Besu's parallel JVM worker threads with minimal
   synchronization while preserving `check_guillotine_worker()` `cold() == 0`.
6. **Lean `Coverage.java`, lock-free `Totals.java`, and compact JIT hot methods**: Reuses
   per-thread `Coverage`/`Scratch`/root `FullHost` with a JMM-safe `owner == currentThread`
   fast lookup, uses per-thread `volatile` `Totals.ThreadTotals` counters, caches `evmcRev` /
   `chainId32` on `EVM`, keeps hot `FullHost` methods under HotSpot's `FreqInlineSize`
   threshold (`<= 325 B`), and preserves full audit-mode (`COVERAGE=...`) parity.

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
