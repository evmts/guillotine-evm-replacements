# Deferred jump maps in ethrex witness validation

**Deferring the host bitmap saved Guillotine 1.35% on 815 transactions and 1.32% on 513.** The 460-transaction repeat showed no clear saving. This is an integration change. Both Guillotine variants use the same VM binary.

Against unchanged LEVM, the deferred adapter won all 12 pairs on the 513-transaction mix. On 815 and 460 transactions the intervals include a tie. With both hosts deferring maps, Guillotine lost on 460 transactions. That sample removes a 53-transaction block with 6,375 frames from the mixed group and starts a fresh process. Repeated timings of these inputs cannot establish a general client ranking.

## Results

Negative changes mean less time. Each row reports separate time medians and the median of the 12 paired percentage changes. The first three comparisons in each group measure Guillotine against LEVM. The final two measure each engine against its own original build.

| Transactions | Comparison | Reference ms | Test ms | Paired change (95% interval) | Wins | With warmup | Process wall |
| ---: | --- | ---: | ---: | ---: | ---: | ---: | ---: |
| 815 | Guillotine vs original LEVM | 159.06 | 159.89 | +0.28% (-0.50 to +1.38%) | 4/12 | +1.15% | +0.92% |
| 815 | Deferred Guillotine vs original LEVM | 159.06 | 158.80 | -0.35% (-1.58 to +0.84%) | 6/12 | +0.39% | +0.45% |
| 815 | Guillotine vs LEVM, both deferred | 158.72 | 158.80 | -0.16% (-0.93 to +0.44%) | 6/12 | +0.71% | +1.61% |
| 815 | Deferral within Guillotine | 159.89 | 158.80 | -1.35% (-1.56 to -1.03%) | 9/12 | -1.34% | -0.67% |
| 815 | Deferral within LEVM | 159.06 | 158.72 | +0.32% (-1.38 to +0.98%) | 6/12 | +0.33% | -0.25% |
| 513 | Guillotine vs original LEVM | 133.06 | 126.46 | -5.44% (-6.07 to -4.04%) | 12/12 | -4.34% | -1.60% |
| 513 | Deferred Guillotine vs original LEVM | 133.06 | 124.65 | -6.51% (-7.14 to -5.91%) | 12/12 | -5.30% | -2.11% |
| 513 | Guillotine vs LEVM, both deferred | 133.28 | 124.65 | -6.60% (-7.75 to -5.82%) | 12/12 | -5.40% | -2.28% |
| 513 | Deferral within Guillotine | 126.46 | 124.65 | -1.32% (-2.66 to -0.39%) | 10/12 | -1.32% | -0.45% |
| 513 | Deferral within LEVM | 133.06 | 133.28 | +0.36% (-0.49 to +0.73%) | 5/12 | +0.36% | +0.18% |
| 460 | Guillotine vs original LEVM | 65.50 | 65.82 | +1.06% (-0.75 to +2.93%) | 4/12 | +3.04% | +2.55% |
| 460 | Deferred Guillotine vs original LEVM | 65.50 | 65.65 | +0.55% (-0.74 to +1.15%) | 4/12 | +2.52% | +2.73% |
| 460 | Guillotine vs LEVM, both deferred | 64.73 | 65.65 | +0.75% (+0.07 to +2.33%) | 3/12 | +2.81% | +3.19% |
| 460 | Deferral within Guillotine | 65.82 | 65.65 | -0.44% (-1.71 to +0.73%) | 7/12 | -0.42% | +0.03% |
| 460 | Deferral within LEVM | 65.50 | 64.73 | -0.28% (-1.51 to +0.35%) | 6/12 | -0.25% | -0.24% |

## Controls

The [opt-in patches and build commands](../../evmc/stateful/witness/deferred/README.md) use ethrex v34.0.0, its x86-64-v3 settings with SSSE3, and Rust 1.100.1. The [binary and patch hashes](builds.json) identify the original controls from the [earlier EPYC campaign](../epyc-witness-20261217/README.md) and the two new executables. The main table uses this run's controls throughout. Differences between executables can include layout and host hashing costs. LEVM reads the map on jumps, so the deferred LEVM build also measures the cost of checking the initialization cell.

Each group contains six qualification processes, including independent digest checks, and 48 timed processes. All 162 retained affinity on CPUs 8–11 of the AMD EPYC 7443P. There were no exclusions. Validation checked block identity, state and receipt roots, gas and transactions. The adapter accounted for every expected frame with zero execution or compilation failures, unhashed frames or contention. The common 33-transaction warmup and the 1,328 distinct scored transactions were disjoint from both earlier training sets of 28,458 and 29,481 signed transactions. The fresh repeat deliberately reuses the final three blocks from the mixed group.

The primary timer covers native stateless validation, including code preparation and adapter scope teardown. It excludes warmup, file reads and node persistence. The two final columns add warmup or measure the whole process, respectively. The four variants ran in balanced order, with each variant at each position three times and before each other variant six times. The 95% intervals use 10,000 paired bootstrap resamples stratified by order with seed 187002.

The [815-transaction](sequence.jsonl), [513-transaction](mixed.jsonl) and [460-transaction](fresh.jsonl) logs include the output, counters, affinity and timing for each process. From the repository root run the following to check the logs and reproduce the table.

```sh
python3 scripts/deferred_witness.py
python3 -m unittest discover -s scripts -p 'test_*.py'
```
