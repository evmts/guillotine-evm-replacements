# Guillotine witness replay on AMD EPYC 7443P

**Guillotine did best on a block with many nested calls.** Against the default EVM it took 7.95% less time in Geth and 12.96% less in ethrex on block 26,600,107. That block supplied 6,375 of 8,172 execution frames in the 513-transaction sample. The next 460 transactions in the same processes took 2.56% longer in Geth and 0.26% longer in ethrex. Repeating those 460 with a fresh process and independent warmup showed no clear improvement for either host.

## Elapsed time

Negative changes mean less time. The reference and shared columns are separate medians. Each change is the median of 12 paired percentage changes. Compare within a row. The validation boundaries differ between clients.

| Reference | Transactions | Reference ms | Shared ms | Change (95% interval) | Wins | With warmup | Process wall |
|---|---:|---:|---:|---:|---:|---:|---:|
| Geth | 815 | 347.03 | 356.60 | +1.70% (-1.25 to +3.59%) | 4/12 | +2.17% | +2.86% |
| Geth, same hashing | 815 | 345.23 | 356.60 | +2.57% (-0.83 to +5.74%) | 3/12 | +2.87% | +5.13% |
| ethrex | 815 | 156.90 | 159.58 | +1.90% (+1.03 to +2.38%) | 0/12 | +2.76% | +3.11% |
| Geth | 513 | 273.61 | 267.71 | -2.26% (-3.27 to -0.08%) | 9/12 | -1.73% | +0.80% |
| Geth, same hashing | 513 | 276.87 | 267.71 | -2.00% (-4.71 to +2.84%) | 7/12 | -1.35% | +0.28% |
| ethrex | 513 | 134.41 | 125.11 | -6.65% (-7.71 to -5.64%) | 12/12 | -5.44% | -2.38% |
| Geth | 460 | 152.48 | 156.48 | -0.97% (-3.91 to +7.62%) | 6/12 | +0.17% | +1.25% |
| Geth, same hashing | 460 | 152.32 | 156.48 | +2.53% (-0.64 to +4.96%) | 3/12 | +3.34% | +2.17% |
| ethrex | 460 | 64.97 | 65.40 | +1.04% (-0.19 to +1.58%) | 4/12 | +3.07% | +1.77% |

The Geth default uses stock hashing. The second Geth row keeps the default EVM and uses the same Keccak implementation as the replacement via a separate library. The Geth interval for 513 transactions includes a tie under this control. ethrex uses its stock implementation. All Guillotine runs use the same opt-in library. The comparison measures stateless validation and excludes full-node persistence.

## Inputs and scope

Each process warmed on block 26,599,886 with 33 transactions and 36 frames. The checks use the archived [warmup and mixed inputs](../mainnet-sequence-20261216/inputs.json) and [consecutive inputs](../witness-code-20261217/inputs.json). Each block has an independent parent witness.

- The [sequence](sequence.jsonl) scored blocks 26,608,672–674 with 815 transactions and 5,565 frames.
- The [mixed sample](mixed.jsonl) scored 26,600,107 and 26,608,787–789 with 513 transactions and 8,172 frames.
- The [fresh follow-up](fresh.jsonl) scored only 26,608,787–789 with 460 transactions and 1,797 frames. We chose this diagnostic after seeing the mixed result. Both hosts executed every replacement frame in Guillotine's interpreter here. No frame used the host's default EVM.

All 1,328 distinct scored transactions and the independent warmup were disjoint by signed transaction bytes from both training sets of 28,458 and 29,481 transactions. The 460 follow-up transactions repeat a subset. The earlier M3 Max warmup at 26,599,538 overlaps the latter training window. These are development inputs used previously. A release test needs an unseen window.

## Verification

The [build manifest](builds.json) records SHA-256 hashes for the binaries, process archives, original timing plans and training payloads. The [opt-in build](../../evmc/stateful/witness/README.md) used Zig 0.17.1, Go 1.26.8 and Rust 1.100.1 on Linux x86-64. We isolated the Rust build outputs for stock and replacement. A preliminary build reused a stock dependency and failed the code-count check before scoring. The timed C bridge object matched the object rebuilt with the [GCC fix](https://github.com/evmts/guillotine-evm-replacements/commit/b29e1f3f71152a76892f548fa90244c6a801b6fc) byte for byte.

Each sample includes seven qualification processes and 60 scored processes. The verification arms independently rechecked hashes. Geth checked the final state, gas, receipts and coverage counters. ethrex validated stateless execution against the header, including gas, bloom, receipts and final state. The header roots in the logs are reference values after successful validation. Frame accounting includes native and interpreted execution inside Guillotine. Unexpected execution failures, dropped frames and unaccounted code lookups invalidate the run.

We pinned processes to logical CPUs 8–11. Two samples checked load on these CPUs and their siblings before launch. One ethrex process in the sequence changed affinity. The runner recorded that attempt in the manifest and repeated the same arm. All 201 accepted processes retained their assigned CPUs. Within each host we randomized the order using every permutation equally. Intervals resample the paired changes within the two order groups 10,000 times using seed 172521. The reported endpoints are sorted entries 250 and 9,750, counting from one. The intervals describe repeated runs of the same inputs.

Geth's Whole timer includes witness construction, processing, validation and teardown. The ethrex timer includes native stateless validation and the lifetime of the code owner in the shared arm. The process clock includes startup, file reads and exit. The primary score excludes warmup. The inclusive change uses the same processes and adds the warmup time.

Run these checks at the repository root to verify each process against the frozen references, recompute paired changes and regenerate the index.

```sh
python3 scripts/linux_witness.py
python3 -m unittest discover -s scripts -p 'test_*.py'
python3 scripts/render-readme.py | diff - README.md
```
