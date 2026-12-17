# Reusing verified code on 815 mainnet transactions

The experimental Guillotine adapters beat their hosts’ default engines on a second three-block sequence. With warmup included, Geth still saved 2.99% and ethrex saved 1.63%. The **standard ethrex adapter took 6.71% longer than stock** on the scored blocks. The benefit requires the experimental code path.

This is a short witness replay on one Apple M3 Max. It measures neither full-node throughput nor a client ranking. The clients use different clocks. Compare engines within each row.

| Client | Default median | Prototype median | Paired elapsed change | 95% interval | Wins | With warmup and 95% interval |
| --- | ---: | ---: | ---: | ---: | ---: | ---: |
| Geth | 267.350 ms | 257.603 ms | −3.54% | −4.46 to −2.47% | 23/24 | −2.99% [−3.77, −1.90] |
| ethrex | 148.245 ms | 143.085 ms | −3.59% | −3.74 to −3.16% | 24/24 | −1.63% [−1.83, −1.32] |

[Sample times](samples.csv) · [Block identities, roots and input hashes](inputs.json) · [Builds and verification counters](builds.json) · [Earlier results](../witness-code-20261216/README.md) · [Source and build notes](../witness-code-20261216/source/README.md)

## What changed

These are the same executable hashes as the earlier comparison. We changed the scored inputs, with no tuning on this sequence. Each process first validated height 26,599,538 and then validated 26,608,672–674 in order using separate parent witnesses. The scored blocks contained 815 signed transactions, 84,502,046 gas and 5,565 VM frames. They share no signed transactions with the warmup, the previous seven development blocks or the two historical training windows. They are part of a previously studied interval of mainnet.

- Geth includes witness database construction, execution, validation and release, with the same Keccak implementation for all arms. Sharing saved 1.08% [0.66, 2.16] versus the current adapter on this clock. A timer restricted to processing and validation would exclude some work that sharing moves into witness construction.
- ethrex measures stateless validation. Sharing saved 9.57% [8.99, 9.86] versus the current adapter and 9.58% [9.30, 9.84] versus the same experimental adapter with digest reuse disabled. The latter control retains the bookkeeping and computes the hash again.
- Independent qualification rehashed each reused digest. Geth recorded 406 hits covering 4,042,117 bytes on the scored blocks. ethrex recorded 5,562 hits covering 57,950,460 bytes. The counter scopes differ. Both hosts checked the block hash, state and receipt roots, gas and transaction count against the reference. Replacement runs accounted for all 6,644 frames including warmup and rejected host fallback. A frame interpreted by Guillotine counts as Guillotine execution.

## Reproduction

The machine had 16 logical CPUs and 64 GB of memory. The nine qualification processes preceded 168 timed processes. Each process started fresh. The 24 rounds ran serially, randomizing client order with a fixed seed. Geth used every permutation of stock, current and shared four times. ethrex used each permutation of stock, current, separate and shared once. The CSV records run order within each client and round. Per-height nanoseconds are elapsed times. Frame totals include warmup. Reuse counters for ethrex are available during qualification only.

For each pair, sum the elapsed time of the relevant heights before forming the percentage change. Take the median of those percentages. Ratios of displayed medians can differ. The 95% intervals use 10,000 paired bootstrap resamples stratified by which arm ran first. They describe variation across repetitions of these specific inputs. The large input and executable files are recorded by digest and stored outside the repository.

Run these checks from the repository root.

```sh
python3 -m unittest discover -s scripts -p 'test_*.py'
python3 scripts/witness_code.py --intervals
python3 scripts/render-readme.py | diff - README.md
```
