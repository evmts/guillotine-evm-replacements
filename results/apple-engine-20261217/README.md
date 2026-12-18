# Comparing the new and previous Guillotine witness adapters

**The current integration beat stock Geth on both machines. The ethrex result depended on the machine.** Across ten blocks, Geth validation took 1.57% less time on the M3 Max and 2.16% less on the M5. Ethrex took 0.93% less time on the M3 Max. Its 0.36% increase on the M5 was inconclusive. On the separate 815-transaction sequence both clients used less validation time on both machines. Including launch and exit erased the ethrex advantage there.

The new adapter makes the current engine measurable. Most of the savings against stock were already present in the previous adapter. The new build edged out the previous one by 0.09% for ethrex on the full M3 Max sample. That difference did not resolve on the M5. On the short Geth sequence, the current library took 0.68% longer than the previous build on the M5. Its interval excluded zero but the sign reversed by launch order. Each library won six of the 12 pairs. The integration remains opt-in.

Block 26,608,601 accounted for 80–81% of current Geth validation time and 89–90% of current ethrex validation time. Its 60 transactions include first use of KZG. This is a whole-block measurement. The [earlier immediate-repeat diagnostic](../m3-witness-20261217/README.md) provides context on initialization. Keep that cost in the primary score.

Both hosts ran identical binaries. The new library targeted the M3. The M5 ran on battery. Each series passed 40 qualifying and 144 timed launches. The second machine ran independently and the two samples remain separate. Each primary replay covered 14,251 scored frames and 36 warmup frames. The 1,579 scored and 33 warmup transactions were disjoint from one another and from 57,939 transactions in two training windows. Both replacement libraries executed exactly 2,325 native frames per full ethrex replay. Geth’s native counts varied, while the total frame counts matched.


## Paired results

The control for each client is its default EVM and normal hashing. Previous uses the d2462d8c adapter. Current uses the bca6022b adapter. Each comparison uses the same 12 rounds on one machine. Times are separate medians. The percentage is the median change in elapsed time within pairs. Negative means faster. The interval covers bootstrap resampling within the two relative orders. Wall time spans process launch to exit. The 815 transactions also appear in the 1,579-transaction sample.

## Apple M3 Max

[Plan](m3/plan.md) · [Raw launches](m3/samples.jsonl) · [Hashes](m3/observations.json)

| Client | Transactions | Reference | Reference ms | Current ms | Change (95% interval) | Wins | Wall time |
|---|---:|---|---:|---:|---:|---:|---:|
| Geth | 1,579 | stock | 2709.15 | 2663.30 | -1.57% (-1.74 to -1.46%) | 12/12 | -1.46% |
| Geth | 1,579 | previous | 2660.59 | 2663.30 | +0.22% (-0.13 to +0.56%) | 5/12 | +0.13% |
| ethrex | 1,579 | stock | 2745.10 | 2719.01 | -0.93% (-1.47 to -0.67%) | 11/12 | -0.68% |
| ethrex | 1,579 | previous | 2721.26 | 2719.01 | -0.09% (-0.65 to -0.01%) | 9/12 | -0.20% |
| Geth | 815 | stock | 284.57 | 259.29 | -8.72% (-10.57 to -6.81%) | 12/12 | -7.46% |
| Geth | 815 | previous | 255.25 | 259.29 | +0.26% (-0.49 to +2.80%) | 4/12 | +0.10% |
| ethrex | 815 | stock | 152.78 | 147.28 | -3.61% (-4.58 to -2.34%) | 11/12 | +0.03% |
| ethrex | 815 | previous | 148.20 | 147.28 | +0.76% (-2.01 to +1.64%) | 5/12 | +0.94% |

| Client | Transactions | Reference | Reference first | Current first | Drop one round | With warmup | Block 26,608,601 |
|---|---:|---|---:|---:|---:|---:|---:|
| Geth | 1,579 | stock | -1.57% | -1.67% | -1.58 to -1.56% | -1.46% | -0.05% |
| Geth | 1,579 | previous | +0.36% | +0.10% | +0.22 to +0.23% | +0.21% | +0.04% |
| ethrex | 1,579 | stock | -0.97% | -0.93% | -0.95 to -0.91% | -0.82% | -0.06% |
| ethrex | 1,579 | previous | -0.09% | -0.12% | -0.09 to -0.08% | -0.08% | -0.05% |
| Geth | 815 | stock | -8.13% | -9.76% | -9.22 to -8.23% | -7.52% | — |
| Geth | 815 | previous | +0.18% | +0.81% | +0.26 to +0.27% | +0.25% | — |
| ethrex | 815 | stock | -3.04% | -4.08% | -3.68 to -3.55% | -1.55% | — |
| ethrex | 815 | previous | +0.86% | -0.38% | +0.43 to +1.08% | +0.71% | — |

The following diagnostic describes the block that first invokes KZG. The last column recomputes the paired change on the other nine blocks against stock. It is exploratory and includes any effects of having already run the omitted block.

| Client | Arm | Block 26,608,601 ms | Share of scored time | Other nine vs stock |
|---|---|---:|---:|---:|
| Geth | stock | 2171.76 | 80.15% | — |
| Geth | previous | 2169.55 | 81.57% | -8.67% |
| Geth | current | 2170.65 | 81.49% | -7.80% |
| ethrex | stock | 2441.04 | 88.99% | — |
| ethrex | previous | 2439.71 | 89.66% | -7.33% |
| ethrex | current | 2439.99 | 89.71% | -7.76% |

## Apple M5

[Plan](m5/plan.md) · [Raw launches](m5/samples.jsonl) · [Hashes](m5/observations.json)

| Client | Transactions | Reference | Reference ms | Current ms | Change (95% interval) | Wins | Wall time |
|---|---:|---|---:|---:|---:|---:|---:|
| Geth | 1,579 | stock | 1514.80 | 1479.96 | -2.16% (-4.39 to -0.44%) | 9/12 | -1.71% |
| Geth | 1,579 | previous | 1467.87 | 1479.96 | +0.54% (-0.28 to +1.83%) | 4/12 | +0.49% |
| ethrex | 1,579 | stock | 1472.70 | 1477.14 | +0.36% (-0.95 to +1.58%) | 5/12 | +0.77% |
| ethrex | 1,579 | previous | 1481.06 | 1477.14 | -0.26% (-2.65 to +3.20%) | 7/12 | -0.21% |
| Geth | 815 | stock | 175.26 | 161.77 | -8.24% (-9.17 to -7.42%) | 12/12 | -6.00% |
| Geth | 815 | previous | 159.72 | 161.77 | +0.68% (+0.12 to +1.08%) | 6/12 | +0.09% |
| ethrex | 815 | stock | 87.12 | 84.71 | -2.43% (-3.40 to -1.93%) | 11/12 | +0.59% |
| ethrex | 815 | previous | 85.08 | 84.71 | +0.12% (-0.66 to +2.42%) | 5/12 | +0.58% |

| Client | Transactions | Reference | Reference first | Current first | Drop one round | With warmup | Block 26,608,601 |
|---|---:|---|---:|---:|---:|---:|---:|
| Geth | 1,579 | stock | -1.46% | -3.04% | -2.76 to -1.55% | -1.97% | +0.26% |
| Geth | 1,579 | previous | +0.36% | +0.68% | +0.54 to +0.55% | +0.54% | +0.84% |
| ethrex | 1,579 | stock | -0.32% | +0.72% | +0.27 to +0.45% | +0.49% | +0.86% |
| ethrex | 1,579 | previous | +0.01% | -0.69% | -0.39 to -0.14% | -0.25% | -0.11% |
| Geth | 815 | stock | -7.97% | -9.71% | -8.32 to -8.16% | -7.75% | — |
| Geth | 815 | previous | -1.48% | +2.22% | -0.02 to +1.39% | +0.45% | — |
| ethrex | 815 | stock | -2.26% | -2.66% | -2.54 to -2.32% | -0.25% | — |
| ethrex | 815 | previous | -0.22% | +0.20% | +0.11 to +0.12% | +0.05% | — |

The following diagnostic describes the block that first invokes KZG. The last column recomputes the paired change on the other nine blocks against stock. It is exploratory and includes any effects of having already run the omitted block.

| Client | Arm | Block 26,608,601 ms | Share of scored time | Other nine vs stock |
|---|---|---:|---:|---:|
| Geth | stock | 1182.39 | 78.42% | — |
| Geth | previous | 1168.31 | 79.81% | -8.10% |
| Geth | current | 1179.34 | 79.74% | -7.32% |
| ethrex | stock | 1299.53 | 88.26% | — |
| ethrex | previous | 1317.00 | 88.94% | -6.77% |
| ethrex | current | 1315.57 | 88.90% | -5.36% |

The second table reports relative changes. The first two columns after the reference split the rounds by which arm ran first. The next column shows the range of median changes after omitting any one round. The last column isolates the whole block that first uses KZG. That block includes other EVM and validation work.

## Scope

This is an integrated client witness comparison. Both clients use their unmodified default EVM in the stock arm. Both replacement arms use the same Geth copy and ethrex retain modes with the native JIT enabled. The previous library was retained from the [prior study](../m3-witness-20261217/README.md). The current build uses the [new adapter](https://github.com/evmts/guillotine-evm-replacements/commit/25f717f6ba5ce92f44e740a580b5e66c5317d4ad). This comparison includes build and integration differences. It cannot assign a change to the upstream VM alone.

Each fresh process starts with 33 transactions at 26,599,886. The primary sum includes all ten scored blocks and first-use initialization. Both launch CPU samples must be below 200% summed process CPU and free disk above 1.3 GiB. Activity can change after launch on this shared machine. The input is a fixed development sample. A full node additionally handles persistent storage, forkchoice, network traffic and head publication.

## Recheck

From the repository root, run `python3 scripts/engine_report.py` to recompute the tables. Supply `--inputs DIRECTORY --training DIRECTORY` to repeat the transaction overlap check against the original witness files and both training archives. Training contains two directories named `prior` and `prior-26599502-26599601`, each with its own `payloads.jsonl`. Keep these files outside the launch directories.

The [M3 input manifest](../m3-witness-20261217/inputs.json) pins all drivers, genesis, the old engine, references and witnesses. Set up a fresh working directory with that manifest as `inputs.json`, the [previous counts](../m3-witness-20261217/native.json) as `native.json` and three subdirectories named `stock`, `previous` and `current`. In each, put the same files at the paths in the manifest. Replace only `current/common156.dylib` with the newly compiled library. On the M3 Max, use `python3 "$repo/scripts/engine_replay.py" "$candidate_sha256"` from that directory. On the M5 the only change was the CPU guard. Run the following with the new library digest and the same scripts. Use a scratch copy of the scripts for this command.

```sh
cp -R "$repo/scripts" ./replay
sed 's/Apple M3 Max/Apple M5/g' replay/engine_replay.py > replay/engine_replay_m5.py
python3 replay/engine_replay_m5.py "$candidate_sha256"
```

For an untimed check alone add `--qualify` in a different fresh directory. The full run includes its own 40 qualifying launches and 144 timed launches. It refuses to overwrite any existing series.
