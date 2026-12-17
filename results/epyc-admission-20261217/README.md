# Should Geth and ethrex wait longer to prepare interpreter blocks?

**Keep the existing policy for now.** Across three samples and two hosts, all six intervals for eight extra calls versus zero included a tie. On the primary 815 transactions, the eight-call setting took 0.44% longer than the default Geth EVM and 0.99% less time than ethrex's LEVM. Both estimates were inconclusive.

The clearest win came from a single block with 6,375 execution frames. On the 513-transaction mix that included it, the unmodified Guillotine library already saved 3.52% in Geth and 6.42% in ethrex. The eight-call trial beat LEVM by 7.11% on this mix, yet changing **only the policy** in the same library saved just 0.03% in ethrex. Both hosts lost time against their defaults on the following 460 transactions in the same processes. Starting those 460 again in fresh processes gave no clear win.

A fixed call count ignores how much code each invocation actually executes. The next comparison should measure whether a contract reuses prepared blocks enough to recover their construction cost. Keep the cache budget fixed and measure cold and warm execution separately.

## Timings

Negative values mean less elapsed time. Each change is the median of ten paired percentage changes. The millisecond columns are separate medians. The two medians can give a different ordering from the paired statistic. Compare within each host.

- **Default** uses the ordinary Geth EVM or stock LEVM. The matched controls use the same Keccak provider in Geth or the deferred jump map in LEVM.
- **Unmodified** uses the original pinned Guillotine library. Every Guillotine arm uses Geth's shared witness code or the [deferred ethrex adapter](../epyc-deferred-20261217/README.md).
- **Zero and eight** run the same instrumented binary with different settings. Zero versus unmodified checks how much the probe and binary layout alone can change timings.

| Client | Transactions | Comparison | Control ms | Trial ms | Paired change (95% interval) | Wins | With warmup | Process wall |
|---|---:|---|---:|---:|---:|---:|---:|---:|
| geth | 815 | Unmodified vs default | 345.26 | 349.11 | +1.00% (-1.30 to +3.19%) | 3/10 | +1.51% | +2.18% |
| geth | 815 | Zero vs unmodified | 349.11 | 352.37 | +1.30% (-2.20 to +3.46%) | 4/10 | +1.38% | +0.53% |
| geth | 815 | Eight vs zero | 352.37 | 349.30 | -0.44% (-3.72 to +1.23%) | 6/10 | -0.43% | +0.39% |
| geth | 815 | Eight vs default | 345.26 | 349.30 | +0.44% (-1.46 to +2.78%) | 5/10 | +0.90% | +1.26% |
| geth | 815 | Eight vs matched control | 341.17 | 349.30 | +1.90% (-0.66 to +3.39%) | 4/10 | +2.40% | +1.92% |
| ethrex | 815 | Unmodified vs default | 159.28 | 159.50 | +0.44% (-0.96 to +1.49%) | 4/10 | +1.31% | +1.71% |
| ethrex | 815 | Zero vs unmodified | 159.50 | 161.23 | +0.28% (-0.17 to +1.67%) | 4/10 | +0.30% | +0.53% |
| ethrex | 815 | Eight vs zero | 161.23 | 157.95 | -1.94% (-3.09 to +0.02%) | 8/10 | -1.93% | -1.06% |
| ethrex | 815 | Eight vs default | 159.28 | 157.95 | -0.99% (-2.01 to +0.69%) | 6/10 | -0.12% | +1.78% |
| ethrex | 815 | Eight vs matched control | 159.14 | 157.95 | -0.67% (-2.86 to +1.30%) | 7/10 | +0.18% | +1.92% |
| geth | 513 | Unmodified vs default | 271.32 | 265.48 | -3.52% (-4.84 to -0.99%) | 7/10 | -2.92% | -0.58% |
| geth | 513 | Zero vs unmodified | 265.48 | 267.29 | +0.58% (-1.99 to +2.05%) | 4/10 | +0.53% | +0.19% |
| geth | 513 | Eight vs zero | 267.29 | 273.38 | +0.60% (-2.50 to +3.63%) | 5/10 | +0.63% | +1.45% |
| geth | 513 | Eight vs default | 271.32 | 273.38 | -0.78% (-5.31 to +2.15%) | 6/10 | -0.28% | +2.20% |
| geth | 513 | Eight vs matched control | 269.95 | 273.38 | -0.05% (-5.28 to +3.06%) | 5/10 | +0.57% | +1.25% |
| ethrex | 513 | Unmodified vs default | 134.86 | 126.36 | -6.42% (-6.99 to -6.11%) | 10/10 | -5.26% | -2.14% |
| ethrex | 513 | Zero vs unmodified | 126.36 | 124.69 | -0.41% (-2.00 to +0.53%) | 7/10 | -0.40% | -0.25% |
| ethrex | 513 | Eight vs zero | 124.69 | 124.86 | -0.03% (-0.64 to +0.43%) | 5/10 | -0.13% | -0.24% |
| ethrex | 513 | Eight vs default | 134.86 | 124.86 | -7.11% (-8.25 to -6.47%) | 10/10 | -5.95% | -3.01% |
| ethrex | 513 | Eight vs matched control | 135.68 | 124.86 | -7.99% (-8.85 to -6.76%) | 10/10 | -6.87% | -3.60% |
| geth | 460 | Unmodified vs default | 152.39 | 151.77 | +0.42% (-2.36 to +4.68%) | 5/10 | +1.27% | +1.13% |
| geth | 460 | Zero vs unmodified | 151.77 | 150.58 | -0.72% (-2.96 to +0.04%) | 7/10 | -0.64% | -1.32% |
| geth | 460 | Eight vs zero | 150.58 | 155.02 | +1.88% (-1.09 to +4.67%) | 3/10 | +1.86% | +2.95% |
| geth | 460 | Eight vs default | 152.39 | 155.02 | +2.03% (-2.42 to +3.73%) | 4/10 | +3.04% | +4.01% |
| geth | 460 | Eight vs matched control | 146.87 | 155.02 | +2.99% (-1.27 to +7.23%) | 3/10 | +3.88% | +4.68% |
| ethrex | 460 | Unmodified vs default | 64.91 | 65.13 | +0.30% (-0.05 to +0.78%) | 3/10 | +2.34% | +2.58% |
| ethrex | 460 | Zero vs unmodified | 65.13 | 64.94 | -0.31% (-0.75 to +1.07%) | 6/10 | -0.31% | -0.50% |
| ethrex | 460 | Eight vs zero | 64.94 | 64.95 | -0.06% (-1.64 to +0.53%) | 5/10 | -0.13% | -0.08% |
| ethrex | 460 | Eight vs default | 64.91 | 64.95 | -0.11% (-1.27 to +0.54%) | 6/10 | +1.92% | +2.10% |
| ethrex | 460 | Eight vs matched control | 64.65 | 64.95 | +0.31% (-0.61 to +0.50%) | 3/10 | +2.26% | +2.20% |

## What drove the mixed result?

The first 53 transactions came from block 26,600,107. The next 460 ran in the same process. The last column repeats the complete 513-transaction comparison after omitting rounds 5 and 7, which were interrupted between processes. These are exploratory paired changes.

| Client | Comparison | First 53 | Next 460 | 513 without interrupted rounds |
|---|---|---:|---:|---:|
| geth | Unmodified vs default | -7.25% | +1.62% | -2.31% |
| geth | Eight vs zero | -1.21% | +4.08% | +1.44% |
| geth | Eight vs default | -8.91% | +5.88% | +0.67% |
| ethrex | Unmodified vs default | -13.87% | +0.86% | -6.48% |
| ethrex | Eight vs zero | -0.25% | +0.23% | -0.14% |
| ethrex | Eight vs default | -14.53% | +1.15% | -7.11% |

## Inputs and checks

The [build instructions](../../evmc/stateful/witness/admission/README.md) use [Guillotine d2462d8c](https://github.com/evmts/guillotine/commit/d2462d8c634f966bce325cf2b49dcff12a3a80f7), the revision pinned by this benchmark. The [manifest](builds.json) records the source and binary hashes. This is an opt-in Linux witness experiment on an AMD EPYC 7443P. Full-node persistence, individual RPC receipt fields and a current-main client ranking remain outside the measurement.

Each process started with 33 transactions in block 26,599,886. The [primary sequence](sequence.jsonl) covers blocks 26,608,672–674. The [mixed run](mixed.jsonl) covers 26,600,107 and 26,608,787–789. The [fresh run](fresh.jsonl) repeats only the last three of those blocks. We compared raw signed transaction bytes. The 1,328 distinct scored transactions and the warmup were disjoint from each other and from both prior training windows of 28,458 and 29,481 transactions. These are reused development samples. Counting the fresh group again would exaggerate coverage.

We accepted 48 qualification processes and 300 timed processes. The adapters validated block identity, state and receipts roots, gas and transaction counts against the [frozen references](../epyc-witness-20261217/README.md). We required full frame accounting, zero fallback to another VM, independent code checks during qualification and confirmation of the active probe setting. The fresh sample had no native JIT frames in either host. Geth's native count varied in the other two samples. Native and interpreted frames together had to match the reference in every block.

Each arm occupied each position twice and ran before each other arm five times. Two preflight samples checked load on CPUs 8–11 and their siblings. All retained processes kept the assigned CPUs at every sample. During mixed round 5 one Geth process lost affinity. Its immediate retry inherited the previous coverage counters, adding exactly the preceding final count to every snapshot. Both attempts were discarded. We resumed the same slot with a newly zeroed coverage file. The free-space guard paused round 7 between processes. No timed process spanned either pause. The manifest preserves both exclusions. Round indices start at zero.

Geth includes witness construction, processing, validation and teardown. ethrex includes stateless validation and release of retained code. The main comparison excludes warmup. The last two columns include warmup and the entire process respectively. The process timer includes file reads, startup and exit. The 95% intervals resample paired changes within the two order groups 10,000 times with seed 227002. They describe run-to-run variation on these fixed inputs.

From the repository root, verify the process records and reproduce the tables.

```sh
python3 scripts/admission_witness.py
python3 -m unittest discover -s scripts -p 'test_*.py'
python3 scripts/render-readme.py | diff - README.md
```
