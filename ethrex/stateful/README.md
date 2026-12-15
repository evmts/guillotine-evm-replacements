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
