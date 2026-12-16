# Shared C Stateful EVMC v12 Bridge (`ethrex` & `Nimbus`)

Shared C host ABI, LIFO `evmc_vm` pool, fail-closed worker verification guard,
and batched storage write-back bridge used by the full stateful
[ethrex](../ethrex/stateful/README.md) (`v34.0.0`) and
[Nimbus](../nimbus/stateful/README.md) (`v0.4.5`) node integrations.

## Contents

- `evmc_guillotine.h`, `profile.h`, `tier2.h`, `writeback.h`, `worker.h`:
  EVMC ABI v12 and Guillotine verification headers matching [`../evmc/stateful/`](../evmc/stateful/README.md).
- `state_host.h`: Public C ABI exposing both the legacy monolithic dispatch entry
  (`state_run` / `state_run_rev`) and the direct typed-vtable fast path (`state_run_v2`).
- `bridge.h`: Write-back (`writeback_v1`) bind/load/apply/stats helpers. Under `state_run_v2`,
  `wb_load` writes directly into Guillotine's `original` and `current` 32-byte destination buffers
  (eliminating the intermediate 64-byte stack buffer, two 32-byte copies, and 18-way switch).
- `host.c`: Audit build (`COVERAGE` JSONL emission, per-frame callback/reversion counters) and shared implementation:
  - Per-thread cached stack bounds (`init_thread_stack`, preserving exact depth-0 containment and 256 KiB headroom guards while eliminating Linux `pthread_getattr_np` `/proc/self/maps` parsing on every transaction).
  - Atomic-load fast path for `state_mode()` and engine initialization (eliminating per-frame `getenv`/`strcmp` and `pthread_once` overhead).
  - Bounded LIFO `evmc_vm` pool (`checkout_vm` / `checkin_vm`) checked out at `depth == 0` with a one-shot `cold_vm_thread` helper when growing the pool from a thread whose TLS Keccak cache is already warm, preserving `check_guillotine_worker()` `cold() == 0` without weakening guards.
  - Per-transaction `StateTx` cache populated lazily at `depth == 0`, reused across nested calls `depth 1..1024`, and invalidated on both depth-0 entry and exit.
  - 512-byte inline child return buffer (`H.call_out`) eliminating `malloc`/`free` in `state_output` for child outputs `<= 512` bytes across arbitrary nesting.
  - Multi-fork Cancun (`12`), Prague (`13`), and Osaka (`14`) revision validation with optional `GUILLOTINE_OSAKA_ONLY=1` fail-closed guard.
  - Fail-closed abort on direct storage callbacks (`get_storage`, `set_storage`, `access_storage`) whenever write-back is enabled.
- `clean.c`: Timed release build (`STATE_TIMED=1`) emitting the `GUILLOTINE_RUN` destructor receipt on teardown and destroying pooled VMs cleanly.
- `verify.sh` & `tests/`: Real-DSO parity, rollback, nested call, Tier 2 JIT lifecycle, multi-threaded LIFO pool, fail-closed abort, and UBSan verification suite.

## Runtime Controls

- `BENCH_MODE`: `stock` or `guillotine` (fail-closed if unset or invalid).
- `GUILLOTINE_EVMC` (or `GUILLOTINE_EVMC_LIB` fallback): Absolute path to `libguillotine_evmc.{so,dylib}` built from [`../evmc/stateful/`](../evmc/stateful/README.md).
- `FUSION`: `1` (default) or `0` (verified worker profile requires `1`).
- `JIT`: `1` (default) or `0` (verified worker profile requires `1`).
- `GUILLOTINE_OSAKA_ONLY`: Optional `1` to restrict accepted EVMC revisions strictly to Osaka (`14`).
- `COVERAGE` (audit `host.c` build only): Optional path for per-transaction JSONL diagnostics.

## Verify

```bash
c-stateful/verify.sh /path/to/libguillotine_evmc.{so,dylib}
# Optional UBSan pass:
EXTRA_CFLAGS="-fsanitize=undefined -fno-sanitize-recover=all" c-stateful/verify.sh /path/to/libguillotine_evmc.{so,dylib}
```

## First VM checkout

Run from the repository root with an absolute path to the stateful frame
library in `GUILLOTINE_EVMC`. Each invocation measures the first VM pool
checkout in a fresh process, including dynamic loading, configuration and
cold worker verification. It stops before any EVM message runs.

```bash
work=$(mktemp -d)
cc -O2 -Wall -Wextra -Werror -pthread c-stateful/tests/first_checkout.c -ldl -o "$work/checkout"
BENCH_MODE=guillotine GUILLOTINE_EVMC="$GUILLOTINE_EVMC" JIT=1 FUSION=1 "$work/checkout"
```

Alternate the library order across fresh processes when comparing builds.
Keep startup inside any end-to-end measurement that normally includes it.
