# Geth Stateful Guillotine Integration (v1.17.11)

Reproducible, full-node stateful integration of Guillotine (`evmts/guillotine` pinned at `d2462d8c634f966bce325cf2b49dcff12a3a80f7`) into upstream `ethereum/go-ethereum` v1.17.11 (`8f1cb1550562e2066276b9b815af025758e03926`) via EVMC v12 + batched write-back (`writeback_v1`), preserving Cold Tier 0, fused Tier 1, adaptive non-LLVM Tier 2 JIT, `131,072`-entry Keccak TLS cache, full `StateDB` journaling, rollback, EIP-7702 delegation, and strict consensus parity (zero stock fallback).

## Layout

- `pins.json`: Upstream Geth v1.17.11 and Guillotine commit pins, toolchain versions, and disjoint EXPB block windows (`26,607,930..26,608,029` prior-only vs `26,608,030..26,609,029` scored).
- `geth.patch`: Minimal unified diff against pristine `go-ethereum@8f1cb1550562e2066276b9b815af025758e03926` (`core/vm/evm.go`, `core/vm/interpreter.go`, `core/blockchain.go`).
- `stateful.go`: `(*EVM).Run` replacement, EVMC host callbacks (`Query`, `Call`), and batched write-back (`ReadSlot`, `Publish`).
- `guillotine_host.go`: `StateDB.GuillotineStore` and `StateDB.GuillotineWarmSlot` hooks preserving Geth's LGPL-3.0 license and journal invariants.
- `host.go` & `receipt_linux.go`: Go CGO bridge, pooled 128 MiB deep-call workers, frame coverage tracking, and Linux `SIGUSR2` `RTLD_NOLOAD` stats receipt. Shared C/ABI headers and `host.c` live in [`../../go-stateful/`](../../go-stateful/README.md).
- `prepare.sh`: Exports a clean patched Geth tree from an upstream checkout or tarball without mutating the source tree.
- `verify.sh` & `tests/`: Standalone CGO `-race` tests (`bridge_test.go`, `isolation_test.go`) and full `core/vm/runtime` differential parity & benchmark suites (`guillotine_host_test.go`, `deep_runtime_test.go`, `parity_test.go`).

## Cached runtime calls

The Geth-specific changes in `host.patch` apply after the shared host files are copied. With the hashed EVMC entry point available, the host can pass the code hash and size on repeat calls. A cold engine cache requests the resolved bytes before execution. A missing entry point keeps the bytecode path. Both paths use Guillotine.

Code metadata is local to a worker slot. A lookup checks all 32 bytes of the code hash. The host reads 23-byte delegation designators from state and skips the metadata shortcut when collecting a witness. Geth's StateDB journals account and slot warming, including reverts. The verification suite checks that successful storage reads remain visible through the access list.

The worker cache test runs nested code on a second OS thread while the first stays pinned. It covers 23, 256, 257 and 16,384 byte contracts and delegated code. Append `--require-hashed` to the verification command for a frame library. A separate instrumented run requires both a cold retry and an omitted-code hit. The timing binary excludes these diagnostics.

Direct creation uses a single destination lookup. The journal mark follows the creator nonce increment and address warming. Failed initcode rolls back the new contract flag, account creation and destination nonce. `TestCreateTargetJournal` compares fresh and prefunded destinations, failed initcode, and code and nonce collisions with stock Geth.

## Build & Verify

Build the shared EVMC library (`control`, `reuse`, or `workspace`) using [`../../evmc/stateful/prepare.sh`](../../evmc/stateful/README.md), then prepare and verify Geth:

```bash
out=$(mktemp -d)
geth/stateful/prepare.sh /path/to/go-ethereum "$out/geth" --with-tests
geth/stateful/verify.sh "$out/geth" /path/to/libguillotine_evmc.so

# Build the full geth node binary:
(cd "$out/geth" && CGO_ENABLED=1 go build -p 2 -mod=readonly -trimpath -o "$out/geth.bin" ./cmd/geth)
```

Runtime environment variables are documented in [`../../go-stateful/README.md`](../../go-stateful/README.md). Set `GUILLOTINE_OSAKA_ONLY=1` for strict Osaka-only mainnet replay.

### Offline witness checks

To check selected blocks without a full local node, use the prepared Geth
module above and a complete frozen Osaka EXPB payload stream. Supply a Geth
RLP stateless witness named `<height>.rlp` for each selected height. Each
witness needs the parent header, any further required ancestors in descending
order, bytecode and MPT nodes for the block. Keep evaluation data out of
training and outside the checkout.

```bash
tool="$PWD/geth/stateful/witness/main.go"
(cd "$out/geth" && CGO_ENABLED=1 go build -mod=readonly -o "$out/witness" "$tool")
python3 scripts/geth_witness.py "$out/witness" /path/to/libguillotine_evmc.so \
  /path/to/expb-26608029-1000/payloads.jsonl /path/to/witnesses 26608802 26608976 26609001
```

The driver pins the entire input by SHA-256, then starts separate stock and
Guillotine processes per block. Each uses sequential execution and Geth's
state validator with no network reader. The output includes artifact hashes
and matched host frame counts (user, nested, speculative, speculative nested,
system, system nested). The opposite engine bank and speculative counters
must be zero, with four Osaka system calls. The driver compares the two host
counter banks with a snapshot taken after block validation. For Guillotine it also requires native plus interpreted frames
and writeback frames to each equal the number of host frames. Unhashed or
contended execution, compilation failures and writeback failures reject the
run. The stock process must have no EVMC activity.

Re-run preparation and rebuild the witness binary to include the counters.
The Linux signal receipt and the offline runner share the same collector.
The offline output omits the thread-local Tier 1 dispatch count. The
process-wide JIT sentinel is not an enablement flag. Use the native and
interpreted counts to see which paths ran. Each block starts a new process,
so these results cannot establish long-running cache hit rates or full-node
performance.

### Replaying distinct prior blocks

To measure how much compiled code survives into a different block, supply
the pinned 100-block stream immediately before the evaluation window. Give
each selected prior height once, in increasing order, with its own witness.

```sh
python3 scripts/geth_witness.py "$out/witness" /path/to/libguillotine_evmc.so \
  /path/to/expb-26608029-1000/payloads.jsonl /path/to/witnesses 26608340 26608802 \
  --prior-payloads /path/to/prior/payloads.jsonl \
  --prior-height 26607954 --prior-height 26608018
```

Each engine starts a fresh process per evaluation height and first executes
the same prior sequence. Each payload reconstructs its own parent state.
The process can reuse compiled code. The driver rejects repeated transaction
bytes across all selected blocks, validates every intermediate result, and
checks cumulative frame totals against the final coverage file. The output
lists warmup separately under `prior_blocks`. Frame, compilation, and
writeback counts are per block. Profile fields and the peak slot count are
process-wide. This check reports coverage only. It does not time full nodes.

### Timing paired witness replays

Append `--pairs 12` to the preceding command to collect twelve pairs per
evaluation height. Use an idle machine and the same CPU limits for both
engines. Each pair runs two fresh processes. Stock runs first in the first
pair, then the order alternates. The pair count must be positive and even.
Without the flag the witness command keeps its original correctness output.

Each entry in `blocks[].pairs[]` records the first engine, all prior blocks,
the measured block and the ratio `stock_over_guillotine`. A ratio above one
favors Guillotine. For each engine the denominator or numerator is the sum
of `block.timing` fields `process_ns` and `validate_ns`, covering Geth's
processor and state validator. Prior executions, witness decoding, database
construction and reporting are outside that sum. Without prior blocks the
first execution includes lazy initialization. Keep cold and warmed runs
separate. Every pair must pass the same validation and coverage checks,
and the driver checks witness hashes and frame counts across pairs.

These are selected stateless replays. They cannot establish a full-node
ranking or the throughput of a complete 1,000-block window.

### Diagnosing an interpreter-only replay

Use a separate prepared Geth tree and the same engine library as the
control. Run the preceding distinct-prior check with the normal binary,
saving stdout to `control.json`. Apply the diagnostic patch only to the
second tree, then build its witness binary.

```sh
patchfile="$PWD/geth/stateful/witness/work.patch"
(cd "$out/diagnostic" && git apply --no-index "$patchfile" &&
  CGO_ENABLED=1 go build -mod=readonly -o "$out/traced" "$tool")
python3 scripts/geth_witness.py "$out/traced" /path/to/libguillotine_evmc.so \
  /path/to/expb-26608029-1000/payloads.jsonl /path/to/witnesses 26608340 26608802 \
  --prior-payloads /path/to/prior/payloads.jsonl \
  --prior-height 26607954 --prior-height 26608018 >traced.json 2>frames.log
python3 scripts/geth_admission.py control.json traced.json frames.log
```

The patch logs one record per finished Guillotine frame. Never time this
build. The audit requires matching reports apart from the executable hash.
It bounds the synchronous self-gas policy in the pinned worker profile.
Code shorter than 256 bytes is ineligible. For longer code, it credits the
entire gas spent by each frame, including children, to the full code hash.
It pools all workers without eviction and processes returns in completion
order. This can overstate available credit, including for recursive calls.
A zero count rules out enough credit for promotion on the observed sequence.
A positive count alone cannot establish that compilation would have paid off.
