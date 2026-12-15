# Nimbus Stateful Guillotine Integration (`v0.4.5`)

Reproducible full-node stateful integration of Guillotine (`evmts/guillotine` pinned at
`d2462d8c634f966bce325cf2b49dcff12a3a80f7`, built with [`../../evmc/stateful/prepare.sh`](../../evmc/stateful/README.md))
into `status-im/nimbus-eth1` (`v0.4.5`) via EVMC v12 + batched write-back (`writeback_v1`)
and the shared [`../../c-stateful/`](../../c-stateful/README.md) C host bridge.

## Provenance

- Derived from the verified 100-block prior-qualified historical archive (`nimbus.patch`,
  `stateful.nim`, `host.c`, `clean.c`, `bridge.h`), which passed 0 failures / 0 fallbacks
  with canonical state-root and receipt parity against stock `Nimbus v0.4.5`.
- Git inputs use the [v0.4.5 release commit](https://github.com/status-im/nimbus-eth1/commit/13599af3830d84403060453afdb33baa4fed1c73).
  The script creates an independent clone so the Makefile can initialize
  pinned vendor submodules without modifying the supplied checkout.
  Tarballs and plain directories must already include vendor dependencies
  for a node build. Their dispatch input is checked against the release blob.

## Improvements Over the Historical Archive

1. **Cached thread stack bounds (`c-stateful/`)**: Eliminates calling glibc
   `pthread_getattr_np` (`/proc/self/maps` open/read/parse on the main thread) on every
   one of ~335,364 transactions in a 1,000-block replay.
2. **Direct typed `StateVtable` (`state_run_v2`)**: Eliminates the 18-way `stateDispatch`
   case switch and the intermediate 64-byte stack copy on every `wb_load` (writing
   `getCommittedStorage` and `getStorage` big-endian words directly into Guillotine's buffers).
3. **Per-transaction `StateTx` cache (`c-stateful/`)**: Eliminates ~1.8M nested `nimTx` FFI
   crossings and their repeated `UInt256.toBytesBE` conversions across subcalls.
4. **512-byte inline child output buffer & fast mode check**: Eliminates `malloc`/`free` in
   `state_output` for typical subcall return data, caches `BENCH_MODE` via TLS + atomic load,
   pre-allocates `LOG` topic sequences via `newSeqOfCap[Topic]`, and skips `stateFree` when
   `r.release.isNil`.
5. **LIFO `evmc_vm` pool**: Reuses a single main-thread-created verified VM on single-threaded
   Nimbus (hitting Guillotine's zero-atomic `ownedCounters` path) while remaining thread-safe
   under concurrent workers.

## Build & Verify

### Local Structural, ABI Alignment & Real-DSO Bridge Verification

```bash
nimbus/stateful/verify.sh "$EVMC_LIB" /path/to/nimbus-eth1-v0.4.5
```

The optional Git checkout argument enables testing both patched exports
and their submodule metadata. Set `NIM` to the path of the Nim compiler to
also link a small probe against each export's `bridge.o` using the same
linker pragma as the node. The complete node build remains a separate step.

### Full Linux Node Build (Nimbus v0.4.5)

```bash
out=$(mktemp -d)
nimbus/stateful/prepare.sh /path/to/nimbus-eth1-v0.4.5 "$out/nimbus" timed
(cd "$out/nimbus" && make -j2 nimbus_execution_client)
```

Pass `audit` as the third argument to `prepare.sh` to compile `bridge.o` from
`c-stateful/host.c` (`COVERAGE` JSONL diagnostics).

### Osaka transaction parity

After preparing a timed Git export and initializing the pinned vendor dependencies,
build the transition tool and compare both engines in separate processes.

```bash
(cd "$out/nimbus" && make -j2 t8n)
python3 nimbus/stateful/tests/transitions.py "$out/nimbus" "$EVMC_LIB"
```

The check reads four original fixture sets from the pinned Nimbus commit and
executes them under Osaka rules. It compares the complete allocation and result
objects, including roots, logs, gas, requests and receipts. It requires the
expected success or failure status and EVMC frame count for each case.
These small transitions do not measure full-node performance.
