# Nethermind Stateful Guillotine Integration (Osaka / BPO2)

Reproducible, production stateful integration of Guillotine (`evmts/guillotine` pinned at `d2462d8c634f966bce325cf2b49dcff12a3a80f7`) into Nethermind 2.3.0 (`NethermindEth/nethermind` pinned at `8b187c8ce01590ea60cfae0aa6cc0665bb70c74e`), preserving all execution tiers (Cold Tier 0, fused Tier 1, adaptive Tier 2 non-LLVM native JIT), Keccak TLS caching (`2^17` entries, `max_input_len = 87`), actual world state, concurrency, cooperative speculative cancellation, rollback, and strict Osaka/BPO2 consensus parity (no stock fallback).

## Layout

- `pins.json`: Upstream GitHub repositories, exact pinned commits, toolchain versions, and disjoint EXPB block windows.
- `native/stateful.zig`: Direct C ABI (`libguillotine_stateful.{so,dylib}`) exposing `nm_new`, `nm_free`, `nm_execute_osaka_v3`, `nm_execute_osaka_v4`, `nm_stats_v1`, `nm_keccak_state`, and `nm_no_llvm_v1`.
- `native/nethermind_host_db.zig`: Nethermind-specific callback database implementing bounded epoch-pinned `WorkerCodeStore` (`64 -> 4096` slots, `32 MiB` budget, `48 KiB` per-contract cap), `code_has_stop_sentinel`, `StorageBackend` (unlocking Tier 0/1 warm slots and Tier 2 JIT `inline_storage = true`), view-local `hot_code` and `host_inline` caches, split lazy host reads (`ops 16–20`), snapshot-aware lazy balance deltas (`op 22` minimum-balance checks and `op 21` delta publication), snapshot-aware dirty account/storage logs, zero-clone outermost ephemeral view, and fail-closed bytecode length & Keccak-256 verification.
- `native/guillotine-stateful.patch`: Minimal unified diff against canonical `evmts/guillotine@d2462d8c634f966bce325cf2b49dcff12a3a80f7` (leaving upstream `src/callback_host_db.zig` and `evmc` targets untouched).
- `managed/Stateful.cs` & `managed/inject.py`: Managed C# bridge for `VirtualMachine<TGasPolicy>` using `[UnmanagedCallersOnly(CallConvs = [typeof(CallConvCdecl)])]`, per-`Worker` `GCHandle` callback context (safe across .NET thread migration and Guillotine `large_stack_worker` hops), 16-entry worker `Address` cache, lock-free `Interlocked` worker pooling, `world.AccountExists` (eliminating `FootprintRecorder._opaque = true` poisoning), split host ops `16–22`, exact 5-bit `BlockContextReads` propagation (unlocking `MempoolFootprints` handoff), and clean `-8` cooperative cancellation (`OperationCanceledException`).
- `build-native.sh`: Reproducible native library build + Zig unit test runner (`zig build stateful`, `zig build test-stateful`).
- `build-node.sh`: Reproducible Nethermind 2.3.0 patched build / `Nethermind.Runner` publish script.
- `build-linux-pgo-bolt.sh`: Portable Linux x86_64 prior-only PGO + BOLT helper (LLVM 23, training strictly on prior blocks `26,607,930..26,608,029`).
- `tests/`: Native ABI (`abi.py`), 13-suite v3+v4 adversarial (`test_adversarial.py`), worker lifecycle & concurrency (`test_lifecycle.py`), ELF stack check (`test_verify_stack.py`), and managed .NET `WorldState` + `FootprintRecorder` + `TransactionFootprint.Matches`/`Replay` + `MempoolFootprints` handoff + cancellation + concurrency (`tests/managed/`).

## Host Callback ABI (v3 + v4)

| Op | Direction / Meaning | FootprintRecorder Impact |
|---|---|---|
| `1` | Full account metadata (`balance[32] \|\| nonce[8]`, exists via `AccountExists`) | `Balance`, `Nonce`, `Liveness`, `Existence` (never `_opaque`) |
| `2` | Cold storage read (`world.Get`) | Slot read precondition |
| `3` | Legacy v3 bytecode query/copy (fail-closed exact length check) | `Code` |
| `4` | Ancestor `BLOCKHASH` | None |
| `5` | `HasStorage` (skipped in v4 for confirmed absent accounts) | Only queried if account exists |
| `6` | Legacy v3 dirty-only account balance/nonce writeback | Account effect (re-reads balance/nonce) |
| `7` | Created account + runtime code publication | `InsertCode` effect |
| `8` | Dirty-only batched storage writeback (up to 64 slots / call) | `SetStorage` effects |
| `9` | `SELFDESTRUCT` registration | Tracker destruction list |
| `10..14` | `LOG0..LOG4` emission | Tracker logs |
| `15` | Return/revert output buffer | None |
| `16` (v4) | `GetCodeHash` (32-byte hash or `0` for empty) | `AccountFields.Code` only |
| `17` (v4) | Single-call `GetCode` into caller buffer (Keccak-256 verified) | `AccountFields.Code` only |
| `18` (v4) | `GetBalance` | `AccountFields.Balance` only |
| `19` (v4) | `IsDeadAccount` | `AccountFields.Liveness` only |
| `20` (v4) | `ITxTracer.IsCancelled` (polled on call boundaries & every 1,024 backedges; returns `-8`) | None |
| `21` (v4) | Delta account publish (41-byte `flags \| bal_delta[32] \| nonce_val[8]`: `AddToBalance[AndCreateIfNotExists]` / `SubtractFromBalance` / `IncrementNonce` / `SetNonce` / `CreateAccount`) | Account effect only (zero readback preconditions) |
| `22` (v4) | `CheckAndNoteMinimumBalance` (`GetBalance` + `NoteMinimumBalance` when sufficient) | `AccountFields.MinimumBalance` when sufficient; exact `Balance` when insufficient |

## Runtime Environment Selection

- Stock Nethermind: `NM_MAINNET_ARM=stock NM_FULL=0`
- Guillotine stateful Osaka/BPO2: `NM_MAINNET_ARM=guillotine NM_FULL=1` (fails closed if `GUILLOTINE_NO_KECCAK_CACHE` is set or if an unsupported fork/tracing mode is requested)
- Optional coverage audit JSONL: `NM_TEST_COVERAGE=/path/to/frames.jsonl`
- Optional process-exit native stats JSON: `NM_DIRECT_STATS=/path/to/stats.json`

### Native stats array

`NM_DIRECT_STATS` writes the 24 values from `nm_stats_v1` as an unlabelled JSON array.
Indexes 0 to 12 are build settings. Indexes 13 to 23 are totals across live and freed workers.
A call that fails before execution finishes is not counted.

| Index | Name | Meaning |
|---|---|---|
| 0 | `keccak_entries` | Keccak cache entries |
| 1 | `keccak_max_len` | Longest cached Keccak input in bytes |
| 2 | `fusion` | 1 if fusion is enabled |
| 3 | `cold_tier0` | 1 if Cold Tier 0 is enabled |
| 4 | `tier2` | 1 if the native JIT is supported |
| 5 | `tier3_llvm` | 1 if the LLVM tier is enabled |
| 6 | `call_threshold` | Tier policy call threshold |
| 7 | `min_code_bytes` | Tier policy minimum code size |
| 8 | `gas_min` | Tier policy minimum gas |
| 9 | `gas_per_byte` | Tier policy gas per code byte |
| 10 | `compile_floor_bytes` | Tier policy compile floor |
| 11 | `cache_capacity` | Native code cache entries |
| 12 | `max_native_bytes` | Native code size limit |
| 13 | `executions` | Top-level executions |
| 14 | `frames` | Executed frames |
| 15 | `native_frames` | Frames run by the native JIT |
| 16 | `compiles` | Completed compilations |
| 17 | `compile_attempts` | Attempted compilations |
| 18 | `compile_failures` | Failed compilations |
| 19 | `evictions` | Native code cache evictions |
| 20 | `tier1` | Change in the engine's `nmTier1` counter |
| 21 | `keccak_cold_starts` | Executions that began with Keccak cache status 0 |
| 22 | `keccak_status_2` | Executions that ended with Keccak cache status 2 |
| 23 | `worker_first_calls` | Executions that were their worker's first call |

## Build & Verify

```sh
# 1. Build libguillotine_stateful + run Zig unit tests
GUILLOTINE_SOURCE=/path/to/guillotine BUILD_JOBS=2 ./build-native.sh --test

# 2. Run all native + managed parity, FootprintRecorder, cancellation, and concurrency tests
GUILLOTINE_SOURCE=/path/to/guillotine NETHERMIND_SOURCE=/path/to/nethermind \
  BUILD_JOBS=2 ./tests/run-all.sh

# 3. Publish full Nethermind.Runner node with libguillotine_stateful
GUILLOTINE_SOURCE=/path/to/guillotine NETHERMIND_SOURCE=/path/to/nethermind \
  BUILD_JOBS=2 ./build-node.sh
```

If `GUILLOTINE_SOURCE` or `NETHERMIND_SOURCE` is a Git checkout, worktree or submodule, the
scripts export the pinned commit and ignore local edits. They fail if it does not contain the
pin. A directory without `.git` is copied as is, so its revision cannot be checked.
Changing `guillotine-stateful.patch` or `inject.py` recreates the matching source tree.

Run `python3 -B tests/native/test_build_inputs.py` from this directory to test this with stub
build tools.

See [../LINUX.md](../LINUX.md) for full Linux x86_64 reproduction, prior-only PGO/BOLT instructions (`26,607,930..26,608,029`), and scored EXPB (`26,608,030..26,609,029`) readiness.

### Linux BOLT output checks

BOLT must preserve the ELF stack program header on the training library and
the optimized library. Both invocations use `--use-gnu-stack=false` so BOLT
allocates space for its new program headers separately. The build checks
the input and both outputs for exactly one read/write, non-executable stack
header. Run `python3 -B tests/native/test_verify_stack.py` from this
directory to test the check without a node or mainnet data.

Run `python3 -B tests/native/test_pgo_checks.py` to exercise the PGO section
and runtime dependency checks with large and interrupted ELF tool output.
Both checks wait for a successful tool exit before accepting the result.
