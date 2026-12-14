# Shared Go Stateful EVMC v12 Bridge

Shared C host ABI, worker verification guard, headers, and test fixture used by both the full stateful [Geth](../geth/stateful/README.md) (`v1.17.11`) and [Erigon](../erigon/stateful/README.md) (`v3.8.3`) node integrations.

## Contents

- `evmc_guillotine.h`: EVMC ABI v12 definitions and factory declarations.
- `profile.h`, `tier2.h`, `writeback.h`: ABI headers matching [`../evmc/stateful/`](../evmc/stateful/README.md).
- `worker.h`: Fail-closed startup guard verifying non-LLVM Tier 2 JIT, cold `131,072`-entry Keccak cache (`max_input_len = 87`), `100 MiB` memory limit, fused Tier 1, cold Tier 0, and batched write-back (`writeback_empty=0`, `writeback=1`, `writeback_batch=1`).
- `host.h`, `host.c`: Pthread-local EVMC VM lifecycle, lock-free handle dispatch, 512B inline return/call output buffers, live native-stack-guarded inline execution (`<= 64` depth with `1 MiB` headroom), and fail-closed `128 MiB` pooled deep-call worker bootstrap.
- `fixtures/erc20_bytecode.hex`: Minimal ERC20 mint/transfer bytecode used by the Geth and Erigon runtime parity suites.

## Runtime Controls

- `GUILLOTINE_EVMC_LIB`: Absolute path to `libguillotine_evmc.{so,dylib}` built from [`../evmc/stateful/`](../evmc/stateful/README.md) (`control`, `reuse`, or `workspace`).
- `BENCH_MODE`: `stock` or `guillotine` (fail-closed if unset).
- `BENCH_JIT`: `1` (default) or `0`.
- `FUSION`: `1` (default) or `0`.
- `GUILLOTINE_OSAKA_ONLY`: Optional `1` to enforce Osaka (`rev == 14`) strictly; by default Cancun (`12`), Prague (`13`), and Osaka (`14`) are accepted and all other revisions abort.
- `GUILLOTINE_DEEP_DEPTH`: Optional integer in `1..64` (default `64`) capping inline recursion depth before handing off to a `128 MiB` pooled deep worker (live native stack bounds are still checked with a `1 MiB` headroom guard and fail closed to the deep worker if unavailable or low).
- `COVERAGE`: Optional path to a 96-byte zero-initialized file for `MAP_SHARED` frame coverage counters (falls back to in-memory counters when unset).
- `FINAL_RECEIPT` (Linux): Optional path written on `SIGUSR2` via `RTLD_NOLOAD` with engine, write-back, and client frame stats.
