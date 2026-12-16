# Mainnet witness diagnostics, December 16, 2026

The [index](../../README.md#mainnet-witness-replay) reports two separate
stateless experiments. Compare engines within a client. The hosts, execution
paths and timing boundaries differ. These samples exclude synchronization,
consensus, disk persistence, RPC and witness acquisition. They cannot rank
full nodes.

## Inputs and timing

- [Block records](inputs.json) pin the nine payload and witness files by
  SHA-256 and give block hashes, roots, gas, transaction counts and frame
  counts. [Executable hashes](binaries.json) identify the measured builds.
  The archive contains measurement data, not the executable or witness files.
- The lighter panel sums five measurements within each round. Block
  26,599,886 followed 26,599,538. Each of 26,608,340, 26,608,802,
  26,608,976 and 26,609,001 followed 26,607,954 and 26,608,018 in a
  fresh process. The 110 scored transactions were disjoint from the
  272 earlier transactions. This panel excludes the earlier execution times.
- The stress case was selected by highest gas use among blocks with 4–55
  transactions in the two frozen windows before timing. Block 26,600,107
  used 48,701,505 gas for 53 transactions. Its 57-transaction warmup at
  26,599,538 was disjoint. Both clients used the same completed witness
  after a missing sibling was recovered and checked against its trie hash.
  The two heavy rows use the same samples, once excluding and once including
  the warmup. Repeating one block estimates run variability for that block.
- [Geth](../../geth/stateful/README.md) used the same executable for both
  arms on an M3 Max with GOMAXPROCS=2. Times sum processing and validation.
  The runner required total CPU load below 65% of one core before each process.
  [ethrex](../../ethrex/stateful/README.md) used separate stock and adapted
  v34.0.0 executables on a shared M5. Both used native KZG and BLS. The timer
  covered validate_blocks_statelessly after decoding and witness preparation.
  The M5 had concurrent work, so small differences deserve caution.
- Both clients checked state and receipt roots, block hash, gas and transaction
  count. The original Geth audit checked per-block counter deltas and binary
  coverage. The ethrex audit used aggregate counters and separate untimed
  per-height traces. No stock fallback was observed in the replacement runs.
  Raw RPC receipt objects were outside these stateless checks.

## Rechecking the table

[Samples](samples.csv) has one row per process, in execution order within each
panel. Position zero runs first. Each of 12 rounds alternates engine order
and reverses the lighter heights. Times are integer nanoseconds. The final
two fields count Guillotine frames over the entire process, including warmup.
Native means Guillotine JIT. Both fields are zero for stock. Each reported
speedup is the median of the 12 stock time / Guillotine time ratios. The
displayed times are separate medians and their quotient can differ.

From the repository root, recheck sample order, counts, coverage totals,
timings and rendered values with the following commands. This rechecks the
summary from archived measurements. It does not execute the original blocks.

```sh
python3 -m unittest discover -s scripts -p test_witness_results.py
python3 scripts/render-readme.py | diff - README.md
```
