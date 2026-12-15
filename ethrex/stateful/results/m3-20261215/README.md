# Stateful ethrex on Apple M3 Max

On December 15, 2026, guillotine-ethrex beat stock LEVM in all 168 timed
comparisons across 14 synthetic workloads. This measures the in-memory
transaction path of ethrex v34.0.0. The [v33 example](../../../README.md)
uses a different transaction path and workloads. Neither measures full-node
mainnet replay.

## Reading the results

[Timings](samples.csv) give nanoseconds per transaction for three arms.
Stock uses LEVM. Both other arms load Guillotine through the stateful
adapter. The index compares stock with the **after** library, built for
Apple M3 in ReleaseFast mode with the [updated bytecode comparison](https://github.com/evmts/guillotine-evm-replacements/commit/2953a85).
The before arm retains the earlier implementation. The [SHA-256 manifest](pins.json)
identifies the measured binaries. The m3 directory denotes before and m3max
denotes after. Both ran on the same machine.

Each round used all three arms in separate processes. The first six rounds
covered all permutations and the second six reversed that sequence. The
two suites switched order each round. Each workload started with fresh
in-memory state and included the first of 10,000 transactions in the timer.
The index reports median times and the median of the paired ratios.
Run `python3 scripts/render-readme.py` from the repository root to regenerate it.

## What the harness checked

- The [core example](core.rs) covers return data, large code, writes,
  reverts and nested calls. The harness compared gas, refund, the selected
  storage value and return data. Each adapter process accounted for
  230,000 frames, 30,000 published writes and 20,000 discarded writes.
- The [extra example](../../tests/adapter_workloads.rs) also compared log
  counts. Each timed adapter process accounted for 350,000 frames and
  330,000 published writes. Both libraries passed the separate 27 parity
  cases and 102 journal cases in the [differential checks](../../README.md).
- [Engine counters](receipts.jsonl) record execution and writeback totals
  per process. The workload named compute_storage_jit runs in a process
  with both interpreted and native frames. The counters do not attribute
  individual frames to specific workloads.

To repeat the fixtures, build both release examples using the
[paired build script](../../tests/build-workloads.sh). For core, copy
`core.rs` as the example source in both trees and pass just `10000` to
each executable. For extra, pass `bench 10000`. Select the arms with
`BENCH_MODE=stock` or `BENCH_MODE=guillotine` and the corresponding
`GUILLOTINE_EVMC` library path. The recorded binary hashes identify this
historical run. Rebuilding current sources can produce different binaries.
