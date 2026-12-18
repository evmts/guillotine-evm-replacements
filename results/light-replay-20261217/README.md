# Two light mainnet blocks without point proofs

**Geth used 2.50% and 6.85% less validation time with Guillotine on the M3 Max. Ethrex showed no clear improvement against the original driver on either block. Including the warmup reversed both Geth wins.** The two blocks are outside the ten-block development set. Neither contained a KZG point evaluation, and neither triggered native JIT execution.

The first validation in each process cost Guillotine about **3 ms extra** on the M3 Max. This exceeded the savings on either scored block. Counting launch through process exit, the four comparisons with the original drivers took 3.59% to 12.00% longer. This limits the conclusion from the [previous ten-block comparison](../point-evaluation-20261217/README.md). A long-lived node should be tested directly, with first use and sustained validation measured separately.

**The [M5 replication](replicate.md) confirmed the Geth gain on block 26,609,014.** Validation took 6.49% less time than the original driver in the median pair, with 20 wins in 24. On 26,608,745 the Geth estimate was 1.82% faster, with the interval spanning zero and opposite signs by launch order. Both ethrex intervals against the original driver also spanned zero. The first validation cost an extra 1.33–1.89 ms. Median paired increases in process time ranged from 4.21% to 13.48% versus the original drivers. The M5 waited for available CPU before the second series. The same load limits applied before every launch on both machines.

## Design

We chose two new blocks from a frozen mainnet payload stream before launching the comparisons. Among previously unmeasured blocks in 26,608,600–26,609,029 with more than one transaction, these used the least gas. This intentionally selects light blocks. Each process validates block 26,599,886 (33 transactions) first, then one other block from its own witness. The blocks are independent. No scored transaction repeats between the new heights, the warmup, the ten previous development blocks or the 57,939 training transactions. The scripts can verify the split byte for byte on the original signed streams.

The [plan](plan.md), [M3 Max schedule](plan-next.md) and [M5 replication](replicate.md) use the [same binaries](../point-evaluation-20261217/point-builds.json) and [launch code](../../scripts/point_replay.py) as the [point verification comparison](../point-evaluation-20261217/README.md). The M5 ran on battery. Timings stay separate by height and machine. This diagnostic does not measure sync, Engine API latency or durable disk publication.

Each block and host has ten qualification processes and 144 timed processes. For each client we shuffle all six launch orders four times. Each process selects one of three configurations.

- **Original** uses the previous unmodified witness driver and the client’s own EVM.
- **Same provider** uses the instrumented client with its default EVM and the standalone proof provider selected. No proof calls are expected, so the library stays unloaded.
- **Guillotine** uses the replacement with code sharing and the same proof provider setting. All timed frames must be accounted for. Zero native frames means the Guillotine interpreter handled them.

The two comparisons for a client share the same Guillotine processes. Each set has 24 pairs. The tables show median block times and median paired elapsed-time changes. Negative means faster. The 95% descriptive intervals resample pairs 10,000 times within each direction of launch order. **With warmup** adds the first block. **Wall** includes launch, setup, input handling, both validations, output and exit. Geth and ethrex use different validation boundaries. Compare only within each client.

The smaller tables use the original driver as the control. Each time difference is the median of paired differences, measured in milliseconds. **Other** is wall time less both validation timers. It includes work outside the timers and cannot isolate process startup by itself. Native frames count compiled execution across both blocks in a process. The medians need not add up to the total.

## M3 Max

| Height | Client | Control | Base ms | Guillotine ms | Change (95% interval) | Wins | With warmup | Wall |
|---:|---|---|---:|---:|---:|---:|---:|---:|
| 26,608,745 | Geth | Original | 11.975 | 11.613 | -2.50% (-3.99 to -1.26%) | 19/24 | +15.44% | +9.58% |
| 26,608,745 | Geth | Same provider | 12.047 | 11.613 | -2.74% (-4.09 to -1.16%) | 19/24 | +15.16% | +8.96% |
| 26,608,745 | ethrex | Original | 5.928 | 5.976 | +1.22% (-0.79 to +2.16%) | 9/24 | +35.01% | +12.00% |
| 26,608,745 | ethrex | Same provider | 5.942 | 5.976 | +0.48% (+0.20 to +0.84%) | 7/24 | +34.84% | +11.13% |
| 26,609,014 | Geth | Original | 14.848 | 14.055 | -6.85% (-9.41 to -4.94%) | 22/24 | +8.34% | +3.59% |
| 26,609,014 | Geth | Same provider | 15.143 | 14.055 | -7.54% (-9.12 to -5.58%) | 23/24 | +8.11% | +4.85% |
| 26,609,014 | ethrex | Original | 7.309 | 7.290 | +0.12% (-0.37 to +1.12%) | 12/24 | +29.17% | +11.72% |
| 26,609,014 | ethrex | Same provider | 7.332 | 7.290 | -0.72% (-1.46 to +0.35%) | 16/24 | +28.09% | +8.27% |

| Height | Client | Original first | Guillotine first | Native frames | Warmup Δ ms | Scored Δ ms | Other Δ ms |
|---:|---|---:|---:|---:|---:|---:|---:|
| 26,608,745 | Geth | -2.81% | -2.34% | 0 | +3.062 | -0.300 | +0.414 |
| 26,608,745 | ethrex | +0.32% | +1.44% | 0 | +3.043 | +0.072 | +0.252 |
| 26,609,014 | Geth | -6.33% | -7.80% | 0 | +3.006 | -1.029 | -0.325 |
| 26,609,014 | ethrex | +0.04% | +0.14% | 0 | +2.950 | +0.009 | +0.327 |

## M5

| Height | Client | Control | Base ms | Guillotine ms | Change (95% interval) | Wins | With warmup | Wall |
|---:|---|---|---:|---:|---:|---:|---:|---:|
| 26,608,745 | Geth | Original | 9.058 | 8.975 | -1.82% (-3.51 to +3.08%) | 13/24 | +10.03% | +5.50% |
| 26,608,745 | Geth | Same provider | 9.558 | 8.975 | -1.93% (-5.98 to -0.38%) | 18/24 | +7.71% | +1.35% |
| 26,608,745 | ethrex | Original | 4.666 | 4.163 | -3.05% (-9.68 to +2.67%) | 14/24 | +19.62% | +7.27% |
| 26,608,745 | ethrex | Same provider | 4.633 | 4.163 | -0.60% (-5.79 to +4.72%) | 12/24 | +24.63% | +8.88% |
| 26,609,014 | Geth | Original | 12.776 | 11.266 | -6.49% (-13.60 to -4.02%) | 20/24 | +3.24% | +4.21% |
| 26,609,014 | Geth | Same provider | 12.285 | 11.266 | -5.17% (-9.86 to +1.18%) | 15/24 | +6.19% | +4.36% |
| 26,609,014 | ethrex | Original | 5.975 | 6.077 | +0.65% (-4.57 to +13.97%) | 12/24 | +24.47% | +13.48% |
| 26,609,014 | ethrex | Same provider | 5.576 | 6.077 | +2.89% (-1.49 to +14.33%) | 10/24 | +24.00% | +17.84% |

| Height | Client | Original first | Guillotine first | Native frames | Warmup Δ ms | Scored Δ ms | Other Δ ms |
|---:|---|---:|---:|---:|---:|---:|---:|
| 26,608,745 | Geth | -3.43% | +2.77% | 0 | +1.633 | -0.166 | +0.208 |
| 26,608,745 | ethrex | -2.36% | -3.05% | 0 | +1.327 | -0.112 | +0.038 |
| 26,609,014 | Geth | -5.27% | -8.28% | 0 | +1.876 | -0.782 | +0.891 |
| 26,609,014 | ethrex | -1.39% | +6.13% | 0 | +1.889 | +0.039 | +1.518 |

## Negative controls

The initial parent witnesses lacked three sibling nodes for the first height and one for the second. In twelve additional offline launches, the original driver, instrumented client and Guillotine all rejected both incomplete witnesses. Geth reported an invalid state root with a missing trie node. The ethrex example stopped on a missing branch child. The [observed errors](rejections.json) identify the missing child and exit status per process. The missing child can differ when the witness lacks several siblings. Each reported hash must be one of the reconstructed nodes. Only completed, verified witnesses entered timing.

## Verification and reproduction

- A Geth conversion of the signed payloads checked the block hashes. The collector authenticated parent accounts and storage with proofs and checked code by hash. A test run with an incomplete witness is ineligible for timing. For nodes missing during branch collapse, the collector accepts only a reconstruction whose hash matches the missing child referenced by the parent witness. Recomputed state roots, receipts and gas must match the original block. Reference Geth also provides the per-block coverage counts.
- [The runner](../../scripts/light_replay.py) checks the exact block identity, state root, receipt root, gas and transaction count. Geth must reconcile the entire coverage file against the original frame counts. The ethrex replacement must reconcile every code lookup, native and interpreted execution, and the process frame total. The original ethrex process validates the block without replacement counters. Proof counts are zero in every instrumented mode. The dual-verifier and code audit modes run only in qualification.
- [Block 26,608,745](26608745-inputs.json) · [Manifest](26608745.sha256) · [M3 Max](m3/26608745.jsonl) · [M5](m5/26608745.jsonl)
- [Block 26,609,014](26609014-inputs.json) · [Manifest](26609014.sha256) · [M3 Max](m3/26609014.jsonl) · [M5](m5/26609014.jsonl)

The first two commands audit the archived outputs in a clean repository. The third additionally requires the original witness triples for the earlier eleven heights and the two new heights, plus the three signed payload streams.

```sh
python3 scripts/light_report.py
python3 -m unittest discover -s scripts -p 'test_light_replay.py'
python3 scripts/light_report.py --witnesses "$WITNESSES" --streams "$STREAMS"
```

For a new run, use an unused [point replay directory](../../evmc/stateful/witness/point/README.md) with the verified warmup files, the new witness triples and the original driver and genesis paths. Supply `point-builds.json` for the binaries being tested. From the repository root run the following commands.

```sh
set -eu
repo=$PWD
cp results/light-replay-20261217/*-inputs.json "$RUN/"
cd "$RUN"
python3 "$repo/scripts/light_replay.py" 26608745 first.jsonl
python3 "$repo/scripts/light_replay.py" 26609014 second.jsonl
```
