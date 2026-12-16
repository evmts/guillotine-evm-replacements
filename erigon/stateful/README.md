# Erigon Stateful Guillotine Integration (v3.8.3)

Reproducible, full-node stateful integration of Guillotine (`evmts/guillotine` pinned at `d2462d8c634f966bce325cf2b49dcff12a3a80f7`) into upstream `erigontech/erigon` v3.8.3 (`0c8ba465bd6377e548dc7ab573adb43c1d6f0cd0`) via EVMC v12 + batched write-back (`writeback_v1`), preserving Cold Tier 0, fused Tier 1, adaptive non-LLVM Tier 2 JIT, `131,072`-entry Keccak TLS cache, `IntraBlockState` journaling, pooled 128 MiB deep-call workers, OCC speculative `state.ErrDependency` cancellation attribution, and strict consensus parity (zero stock fallback).

## Serial root calls

Erigon resolves the contract, takes its snapshot and runs the chain transfer callback before the bridge selects the fast path. A serial, zero-value call with a resolved account, one owned snapshot, no tracer and no state restoration can reuse a paired host and stack. The general Guillotine path handles other frames. The Erigon-only C changes in `root.patch` apply after copying the shared bridge.

Only the outer frame can copy calldata into the shared argument buffer. The nested-call test crosses the 64-frame direct-call limit, reads the parent input after the child returns and checks BLOBHASH across successive transactions with and without blobs. The transfer test covers rejection, visible writes and rollback. Both tests compare gas with stock Erigon.

The hashed root path can write directly into the transaction output buffer when its backing storage is disjoint from calldata. It keeps the message on the C stack and initializes transaction context even if the first call on a worker hits cached code. Only the explicit bridge miss flag requests a retry. Engine errors propagate without executing a second time.

`TestGuillotineRootFreshSlot` exhausts the pool between calls and checks the block number and origin after 65 nested calls. The lifecycle tests check cancellation cleanup, the root binding after a stack spill, revision and gas bounds, and separation of error status from cache misses.

## Nested calls and storage

The Erigon bridge passes a view of the C request and response to Go for the duration of the callback. Startup checks compare the sizes and field offsets on both sides. A read with no pending writes or commits can fill the original and current storage words directly. A call with one pending write can publish it and prepare the child in the same callback. The state database retains ownership of journaling and rollback.

`TestGuillotineWarmRollback` runs the same nested call under RETURN and REVERT. When the child first accesses the leaf, reverting it costs the parent an extra 2,500 gas on the next access. Warming the leaf in the parent removes that difference. The verification script requires all four results from each engine and compares their remaining gas and output.

## Runtime code reuse

When Erigon supplies a code hash for nonempty runtime code up to 24,576 bytes, the frame build can use `guillotine_evmc_execute_into_hashed_v1`. The engine verifies the Keccak digest before caching its own copy. Active frames pin that copy so that nested execution cannot evict it. A hit uses the pinned bytes for execution, including STOP, CODESIZE and CODECOPY. The caller must supply the hash of the resolved code. A hit does not compare the input bytes again.

For eligible root and nested calls the bridge can omit the bytecode. On a cold miss it fetches bytes at the resolved address and retries before executing any instructions. A digest mismatch rejects execution. Older libraries keep receiving code through the existing Guillotine interface. Both routes retain the selected engine.

`verify.sh` runs `TestLargeCodeHashedParity` under stock Erigon and Guillotine. It checks nested cache pressure, large calls including CALLCODE, reverted writes and EIP-7702 delegation. For the frame build, append `--require-hashed` to the verification command. It runs a separate instrumented test and requires a successful cold retry and an omitted-code hit. The test diagnostics are absent from timing builds. Omit the flag for older libraries.

## Layout

- `pins.json`: Upstream Erigon v3.8.3 and Guillotine commit pins, toolchain versions, and disjoint EXPB block windows (`26,607,930..26,608,029` prior-only vs `26,608,030..26,609,029` scored).
- `erigon.patch`: Minimal unified diff against pristine `erigon@0c8ba465bd6377e548dc7ab573adb43c1d6f0cd0` (`execution/vm/evm.go`, `execution/vm/interpreter.go`, `execution/state/intra_block_state.go`, `execution/stagedsync/exec3_parallel.go`, `execution/protocol/txn_executor.go`).
- `stateful.go`: `(*EVM).Run` replacement, EVMC host callbacks (`Query`, `Call`), batched write-back (`ReadSlot`, `Publish`), and OCC attempt/cancellation hooks (`BeginFrameCount`, `EndFrameCount`, `PublishFrameCount`, `RecordDependencyAbort`).
- `guillotine_wb.go`: `IntraBlockState.GuillotineObservesStorage` guard preserving Erigon's LGPL-3.0 license.
- `host.go` & `receipt_linux.go`: Go CGO bridge, pooled 128 MiB deep-call workers, OCC poison/cancellation ledger, frame coverage tracking, and Linux `SIGUSR2` `RTLD_NOLOAD` stats receipt. Shared C/ABI headers and `host.c` live in [`../../go-stateful/`](../../go-stateful/README.md).
- `prepare.sh`: Exports a clean patched Erigon tree from an upstream checkout or tarball without mutating the source tree.
- `verify.sh` & `tests/`: Standalone CGO `-race` tests (`bridge_test.go`, `occ_test.go`, `lifecycle_test.go`) and full `execution/vm/runtime` differential parity & benchmark suites (`guillotine_host_test.go`, `deep_runtime_test.go`, `parity_test.go`).

## Build & Verify

Build the shared EVMC library (`control`, `reuse`, `workspace`, or `frame`) using [`../../evmc/stateful/prepare.sh`](../../evmc/stateful/README.md), then prepare and verify Erigon:

```bash
out=$(mktemp -d)
erigon/stateful/prepare.sh /path/to/erigon "$out/erigon" --with-tests
erigon/stateful/verify.sh "$out/erigon" /path/to/libguillotine_evmc.so

# Build the full erigon node binary:
(cd "$out/erigon" && CGO_ENABLED=1 go build -p 2 -mod=readonly -trimpath -o "$out/erigon.bin" ./cmd/erigon)
```

Runtime environment variables are documented in [`../../go-stateful/README.md`](../../go-stateful/README.md). Set `GUILLOTINE_OSAKA_ONLY=1` for strict Osaka-only mainnet replay, and retain synchronous EXPB commit flags (`--exec.serial --sync.parallel-state-flushing=false --fcu.background.prune=false --fcu.timeout=0`) identically on both stock and Guillotine arms.
