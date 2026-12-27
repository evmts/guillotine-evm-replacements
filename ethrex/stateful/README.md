# ethrex Stateful Guillotine Integration (`v34.0.0`)

Reproducible full-node stateful integration of Guillotine (`evmts/guillotine` pinned at
`d2462d8c634f966bce325cf2b49dcff12a3a80f7`, built with [`../../evmc/stateful/prepare.sh`](../../evmc/stateful/README.md))
into `lambdaclass/ethrex` (`v34.0.0`) via EVMC v12 + batched write-back (`writeback_v1`)
and the shared [`../../c-stateful/`](../../c-stateful/README.md) C host bridge.

## Provenance

- Derived from the verified 100-block prior-qualified historical archive (`ethrex.patch`,
  `stateful.rs`, `host.c`, `clean.c`, `bridge.h`), which passed 0 failures / 0 fallbacks
  with canonical state-root and receipt parity against stock `ethrex v34.0.0`.
- The [v34.0.0 release](https://github.com/lambdaclass/ethrex/commit/9fc282ff3fd8296444a29bca8dac2c5226485a0b)
  matches both patch input blobs. Git exports use the commit in `pins.json`
  regardless of checkout position. For unpacked trees and tarballs the script
  checks the workspace manifest, lockfile and both patch inputs. Use a Git
  clone to establish the identity of the entire source tree.

## Improvements Over the Historical Archive

1. **Direct typed `StateVtable` (`state_run_v2`)**: Eliminates the 18-way `state_dispatch`
   switch and the intermediate 64-byte stack buffer + two 32-byte `memcpy`s on every
   `wb_load` (writing `original` and `current` directly into Guillotine's destination buffers).
2. **Shared LIFO `evmc_vm` pool (`c-stateful/`)**: Shares Tier 2 native compilations and
   exact-byte bytecode digest caches across rayon speculative warmer threads and the
   canonical execution thread (eliminating per-thread cold resets and redundant compilations).
3. **Cached thread stack bounds & atomic `state_mode_fast()`**: Eliminates Linux glibc
   `pthread_getattr_np` (`/proc/self/maps` parsing) on every transaction and eliminates
   per-frame `getenv`/`strcmp` and cross-FFI mode checks.
4. **Per-transaction `StateTx` cache & 512-byte inline child return buffer**: Eliminates
   nested `op 9` FFI crossings and `malloc`/`free` churn for typical child outputs.
5. **Zero-copy empty-slice fast paths**: Skips `Bytes::copy_from_slice`, `state_output`,
   and `state_free` FFI calls when outputs/calldata/release hooks are empty/null, and
   pre-allocates `LOG` topic vectors directly from `[u8; 32]` slices.
6. **Thread-local flat undo journal & direct nested execution (`StateCtx` / `StateScratch`)**:
   Replaces per-nested-call LEVM `CallFrame`, `Stack`, `Memory`, `Box<Substate>`, and
   `CallFrameBackup` allocations and `O(depth^2)` hash-map merges with a reusable
   thread-local flat undo journal (O(1) 24-byte stack checkpoints, O(1) commit, LIFO
   rollback), small-vec warm/original/transient sets with overflow hash maps, lazy
   tx-start original storage tracking, single-lookup writeback (`state_wb_apply`),
   direct-mapped 32-slot per-tx bytecode cache shared across `get_code_size`,
   `copy_code`, and `call`, direct child EVMC return ownership transfer, zero-copy
   child calldata / initcode / precompile execution, empty-code EOA short-circuit,
   8-byte-aligned `FastAddr` BPO2 precompile checks, and `state_mode_fast()`-gated
   top-level `Substate::push_backup` elision on L1 `CALL` transactions (leaving stock
   mode untouched).
7. **Direct L1 BPO2 `CALL` transaction fast path (`state_new_fast_l1_bpo2`,
   `state_execute_bpo2_fast`, `VM::reclaim_into` fast reclaim)**: Strictly gated on
   `state_mode_fast()` for standard L1 BPO2 `CALL` transactions (zero change to stock
   mode), skips dead per-tx LEVM setup (`Substate::initialize` hash-set allocations,
   `Vec<Rc<RefCell<DefaultHook>>>`, `CallFrameBackup` cloning, `Code::clone()`,
   and empty-collection drop glue on `reclaim_into`), runs every consensus validation
   in exact spec order before mutating sender state, borrows top-level bytecode
   directly from `db.codes`, executes through `state_run_v2` (no interpreter fallback),
   and finalizes refunds/fees directly.
8. **Cache-friendly callback & writeback hot paths**: Const-initializable `StateScratch`
   with cold `Box<StateOverflow>`, 64-byte-aligned per-tx `code_cache` storing validated
   account pointers (`cur_acc_ptr` guarded by `current_accounts_state.len()`), per-frame
   `slot_ptrs` value-pointer cache avoiding redundant `acc.storage` lookups on `wb_apply`,
   unified tx-start original storage lookup via `slot_undo` + 64-bit `slot_undo_tags`
   (with lazy `orig_slots_map` sync for >64-write txs), native-endian `FastAddr` + packed
   4-byte `warm_addr_tails`, and branchless 64-bit U256/tag helpers.

## Build & Verify

### Local Rust FFI + Real-DSO Verification (Zero External Crate Dependencies)

```bash
ethrex/stateful/verify.sh "$EVMC_LIB" /path/to/ethrex-v34.0.0
```

Omit the repository argument to run only the standalone checks. With a
repository the test also prepares both the timed and audit source trees.

### Full Linux Node Build (ethrex v34.0.0)

```bash
out=$(mktemp -d)
ethrex/stateful/prepare.sh /path/to/ethrex-v34.0.0 "$out/ethrex" timed
(cd "$out/ethrex" && CARGO_BUILD_JOBS=2 cargo build --locked --release --bin ethrex)
```

Pass `audit` as the third argument to `prepare.sh` to build with `c-stateful/host.c`
(`COVERAGE` JSONL diagnostics). Runtime controls (`BENCH_MODE`, `GUILLOTINE_EVMC`,
`GUILLOTINE_OSAKA_ONLY`) are documented in [`../../c-stateful/README.md`](../../c-stateful/README.md).

### Preparation regression checks

Choose a new output path outside the source directory. It may be inside
another worktree. Preparation checks for both the VM include and the bridge
link step before reporting success. After a preparation error, correct the
input and retry with the same path. Existing output directories are preserved.

Run these offline checks from the repository root. The first uses synthetic
release files, Git and a C compiler. The second uses Cargo and a local stub
of the C build dependency to check header invalidation.

```sh
python3 -B -m unittest discover -s ethrex/stateful/tests
python3 -B -m unittest discover -s ethrex/tests
```

### Differential LEVM fixtures

Use a pristine v34.0.0 source directory and an absolute path to the stateful
EVMC library. Supply fresh build and results directories outside the source
tree. The build script exports the pinned revision for Git inputs and checks
key release blobs for unpacked inputs. It keeps the Cargo targets separate.

```bash
ethrex/stateful/tests/build-workloads.sh /path/to/ethrex /tmp/ethrex-pair
python3 ethrex/stateful/tests/run-workloads.py /tmp/ethrex-pair \
  /absolute/path/to/libguillotine_evmc.so /tmp/ethrex-results
```

Both release binaries run the same Rust example. The 27 parity cases compare
execution results, gas, refunds, logs, access lists, account snapshots and
transaction state transitions. In the static-call rejection fixture, the
adapter may cache a read of absent address 0x99. The check permits that
specific empty, unmodified cache entry and compares the full transition list.
The raw logs retain both snapshots.

Before timing, another 102 cases compare the complete journal results byte
for byte. These exercise repeated writes and restores across 1–128 slots,
and forward and reverse calls to 1–96 child accounts. They cover child and
parent reverts, value transfer, and stateless execution. The adapter must
account for all 1,734 frames, 492 published writes and 480 discarded writes.

The runner alternates stock and replacement order for six pairs. Each process
uses fresh in-memory state per workload, then runs 10,000 consecutive transactions
including the first execution. Each pair must agree on gas, refund, log count,
the selected slot and final output. The runner also checks the EVMC frame and
writeback totals. It reports the median of paired stock time divided by adapter
time. These synthetic transaction timings exclude node I/O and consensus.
Retain the audit build and the canonical replay checks for full-node scoring.
