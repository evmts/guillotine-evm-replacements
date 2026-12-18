# Guillotine in Geth and ethrex on Apple M3 Max

**On ten mainnet blocks, Guillotine reduced Geth validation time by 1.89% and ethrex validation time by 0.33%.** Guillotine won all 12 Geth pairs and still saved 1.71% on process wall time. The ethrex result depended on launch order. Its process wall time increased by 0.12% at the paired median. Only Geth showed a consistent gain across validation, warmup-inclusive and process timings.

One block with 60 transactions consumed 80% of stock Geth time and 89% of stock ethrex time. Both clients encountered KZG initialization. The primary score includes that cost. Smaller workloads show why comparing only the fastest subset would overstate the gain.

## How to read the comparisons

The [plan](plan.md) fixes the primary workload, the order, the load limit and the interval rule. The first three timing rows cover the same ten blocks. The three smaller groups reuse blocks from that run. Each group starts a fresh process with its own 33-transaction warmup at 26,599,886. The groups test how sensitive the result is to the preceding blocks. They cannot be added together.

| Group | Scored heights | Transactions |
|---|---|---:|
| ten | 26,600,107 · 26,608,340 · 26,608,601–602 · 26,608,672–674 · 26,608,787–789 | 1,579 |
| sequence | 26,608,672–674 | 815 |
| mixed | 26,600,107 · 26,608,787–789 | 513 |
| fresh | 26,608,787–789 | 460 |

Each client validates blocks in height order against separate parent witnesses. Heights can have gaps. The results measure stateless witness validation, with different clocks in the two clients. A full-node comparison must also cover access to live state, forkchoice, persistence, reads and restart.

Geth uses its own EVM and native hashing as the primary control. “Geth, same hashing” uses its own EVM with a standalone provider for code hashes. The shared arm uses Guillotine with verified code copies. ethrex compares stock LEVM against Guillotine with retained immutable code. Both replacement clients load the same library. Only compare times within the same row.

The times are separate medians. Change is the median of 12 paired percentage changes in elapsed time. A negative sign means Guillotine took less time. The 95% intervals resample the two launch orders separately with 10,000 draws, seed 239521. Each pair runs in both orders six times. Each Geth arm appears in each position four times. Intervals describe variation across repetitions on this machine. They do not capture variation across mainnet workloads. The subset and stage comparisons are exploratory.

| Reference | Transactions | Control ms | Guillotine ms | Change (95% interval) | Wins | Including warmup | Process wall |
|---|---:|---:|---:|---:|---:|---:|---:|
| Geth | 1,579 | 2711.51 | 2661.72 | -1.89% (-2.16 to -1.77%) | 12/12 | -1.77% | -1.71% |
| Geth, same hashing | 1,579 | 2690.31 | 2661.72 | -1.12% (-1.29 to -0.70%) | 12/12 | -1.02% | -0.88% |
| ethrex | 1,579 | 2737.61 | 2723.68 | -0.33% (-0.75 to -0.07%) | 9/12 | -0.22% | +0.12% |
| Geth | 815 | 279.60 | 260.65 | -6.98% (-8.15 to -3.82%) | 12/12 | -5.84% | -4.82% |
| Geth, same hashing | 815 | 273.44 | 260.65 | -4.21% (-5.26 to -2.55%) | 12/12 | -3.15% | -2.52% |
| ethrex | 815 | 153.58 | 147.52 | -3.11% (-5.50 to -2.10%) | 12/12 | -1.15% | -0.70% |
| Geth | 513 | 217.88 | 200.68 | -8.33% (-9.56 to -6.31%) | 12/12 | -6.81% | -5.23% |
| Geth, same hashing | 513 | 208.54 | 200.68 | -3.45% (-5.56 to -2.15%) | 12/12 | -2.12% | -1.69% |
| ethrex | 513 | 131.58 | 117.30 | -11.25% (-11.71 to -9.54%) | 12/12 | -8.74% | -5.27% |
| Geth | 460 | 120.28 | 113.13 | -6.28% (-7.36 to -5.02%) | 12/12 | -3.52% | -2.51% |
| Geth, same hashing | 460 | 117.64 | 113.13 | -4.45% (-4.93 to -3.32%) | 12/12 | -2.06% | -1.26% |
| ethrex | 460 | 60.47 | 59.91 | -1.19% (-2.68 to -0.09%) | 9/12 | +3.61% | +2.61% |

## Where time went

The first scored block, 26,600,107, has 53 transactions and 6,375 execution frames. Removing its timer from the ten-block sum leaves a 1.58% Geth advantage. The remaining ethrex change is inconclusive. The later blocks still used the caches populated during that first block.

In Geth, setup took 13.46% less time against default hashing and 1.50% more time with the control hash provider. Processing improved in both comparisons. The data support separating the cost of preparing witness code from the cost of executing it.

In ethrex, the 513-transaction mix was 11.25% faster. With the 53-transaction block absent, the other 460 transactions alone were 1.19% faster, and including warmup made the replacement 3.61% slower. Both hosts ran this smaller workload entirely in the interpreter on the replacement path. The first 33 transactions cost roughly three additional milliseconds per replacement process in each host.

In the next table the block ranges refer to timers **inside** the ten-block process. Setup, processing and validation cover all ten scored blocks. The warmup row is separate. The ranges overlap with the stage timers.

| Reference | Ten-block metric | Control ms | Guillotine ms | Change (95% interval) | Wins |
|---|---|---:|---:|---:|---:|
| Geth | 26,600,107 | 100.13 | 89.88 | -10.56% (-12.61 to -8.49%) | 12/12 |
| Geth | Following nine | 2611.61 | 2571.73 | -1.58% (-1.79 to -1.45%) | 12/12 |
| Geth | 26,608,601 | 2172.28 | 2168.89 | -0.12% (-0.47 to -0.04%) | 10/12 |
| Geth | 26,608,672–674 | 284.53 | 259.60 | -8.96% (-10.82 to -6.21%) | 12/12 |
| Geth | 26,608,787–789 | 116.69 | 107.57 | -7.29% (-8.48 to -6.00%) | 12/12 |
| Geth | Warmup only | 6.53 | 9.54 | +46.33% (+42.28 to +50.19%) | 0/12 |
| Geth | Witness setup | 152.71 | 132.02 | -13.46% (-14.03 to -12.81%) | 12/12 |
| Geth | Processing | 2487.35 | 2457.18 | -1.14% (-1.56 to -0.87%) | 12/12 |
| Geth | Validation | 71.03 | 72.66 | -0.28% (-7.36 to +9.26%) | 6/12 |
| Geth, same hashing | 26,600,107 | 96.73 | 89.88 | -7.70% (-8.87 to -6.32%) | 12/12 |
| Geth, same hashing | Following nine | 2592.97 | 2571.73 | -0.88% (-1.01 to -0.49%) | 11/12 |
| Geth, same hashing | 26,608,601 | 2169.80 | 2168.89 | -0.04% (-0.09 to -0.02%) | 10/12 |
| Geth, same hashing | 26,608,672–674 | 272.66 | 259.60 | -4.91% (-6.76 to -3.29%) | 11/12 |
| Geth, same hashing | 26,608,787–789 | 111.93 | 107.57 | -3.72% (-6.68 to -1.80%) | 10/12 |
| Geth, same hashing | Warmup only | 6.77 | 9.54 | +39.56% (+36.36 to +44.50%) | 0/12 |
| Geth, same hashing | Witness setup | 129.95 | 132.02 | +1.50% (+0.60 to +1.85%) | 2/12 |
| Geth, same hashing | Processing | 2484.38 | 2457.18 | -1.03% (-1.20 to -0.82%) | 12/12 |
| Geth, same hashing | Validation | 73.96 | 72.66 | -2.61% (-7.66 to +0.82%) | 8/12 |
| ethrex | 26,600,107 | 70.59 | 59.34 | -16.37% (-17.48 to -14.16%) | 12/12 |
| ethrex | Following nine | 2667.63 | 2663.66 | +0.13% (-0.38 to +0.32%) | 5/12 |
| ethrex | 26,608,601 | 2436.93 | 2440.50 | +0.15% (+0.07 to +0.36%) | 2/12 |
| ethrex | 26,608,672–674 | 149.39 | 145.30 | -3.55% (-4.61 to -0.80%) | 10/12 |
| ethrex | 26,608,787–789 | 59.46 | 58.89 | -1.14% (-1.82 to -0.21%) | 9/12 |
| ethrex | Warmup only | 2.87 | 6.04 | +111.46% (+105.44 to +119.14%) | 0/12 |

| Reference | Median share of time at 26,608,601 | Guillotine share |
|---|---:|---:|
| Geth | 80.20% | 81.50% |
| Geth, same hashing | 80.68% | 81.50% |
| ethrex | 89.11% | 89.65% |

## What made block 26,608,601 so expensive?

This question came up after timing. In four **separate** full-workload diagnostics I sampled each new driver's stacks with macOS `sample` for one second at a 2 ms interval, starting about 400 ms after launch. Stock Geth showed the point evaluation precompile entering `gokzgInit` and `NewContext4096`. The Geth replacement sample showed BLS12-381 work without enough caller information to attribute all of it to setup. Both ethrex samples showed `point_evaluation`, `verify_kzg_proof` and `load_trusted_setup`. Each of these four runs passed the original validation checks. Profiling overhead is excluded from the main results.

The [separate diagnostic](repeat.jsonl) uses the same binaries with warmup 26,599,886 and **two copies** of 26,608,601 in each fresh process. Its explicit height list replaces the ten-block list in the runner. All launches use qualification settings. These repeated transactions are deliberately outside every score and interval. The two passes also share ordinary caches, so the time difference alone cannot isolate KZG setup. One observation per arm gives no estimate of variability.

| Client | Arm | First validation ms | Immediate repeat ms |
|---|---|---:|---:|
| geth | stock | 2170.66 | 17.50 |
| geth | shared | 2172.95 | 17.26 |
| ethrex | shared | 2438.45 | 6.99 |
| ethrex | stock | 2438.19 | 7.12 |

An earlier diagnostic attempt stopped during Geth's shared run because its code-reuse check failed. It wrote the first two passing records but did not preserve the rejected counters. The table comes from the complete rerun, which wrote each record before checking it. All five diagnostic processes in that rerun passed, including an extra ethrex verification pass. None entered the 268-process study. The repeated block can reuse code across validations, so this diagnostic cannot demonstrate a throughput win.

I repeated the same Geth shared diagnostic [six more times](rechecks.jsonl). All six had the expected 326 frames across the three validations and zero reported VM failures. On attempts 1, 2, 4 and 5 the second validation prepared all 68 code blobs but made zero witness-table queries. This fails the original rule requiring at least one reuse hit per block. A [verified digest cache hit](../../evmc/stateful/prebound.patch#L1863) can return code before [the witness lookup](../../evmc/stateful/witness/engine.patch#L75). The counters do not prove which earlier path supplied each frame. All six rechecks remain unscored. The audit reproduces exactly which attempts failed without changing the hit requirement.

## Execution coverage

Each ten-block process covered 14,251 scored execution frames and 36 warmup frames. In the 12 timed shared runs, ethrex counted 2,325 native and 11,962 interpreted frames each time. Geth's native count ranged from 555 to 1,656 with the balance interpreted. Each replacement frame had to be accounted for. All scored launches passed, with zero reported fallback or execution failures. This covers the instrumented routes in these binaries.

## Does launch order matter?

The 16-core M3 Max ran macOS 27.2.1 with screen sharing active, normal priority and no CPU pinning. Before each process the runner sampled total CPU usage twice, at least 350 ms apart, requiring both readings below 200% where 100% is one core. The 480 timed launch readings ranged from 69.1% to 196.9%, with a median of 138.9%. This check cannot eliminate interference during validation. The minimum free space across all launches was 6.39 GiB.

The first two columns of changes split the 12 pairs by relative launch order. The lower-load half uses the six pairs with the smallest maximum prelaunch CPU reading across both arms. The final column shows the range of medians after omitting each pair in turn. No timed processes were dropped from the primary comparison.

| Reference | Sample | Control first | Guillotine first | Lower-load half | Drop one pair |
|---|---|---:|---:|---:|---:|
| Geth | ten | -1.85% | -2.02% | -1.93% | -1.92 to -1.86% |
| Geth, same hashing | ten | -1.14% | -0.97% | -1.20% | -1.14 to -1.09% |
| ethrex | ten | +0.01% | -0.63% | -0.63% | -0.42 to -0.23% |
| Geth | sequence | -5.08% | -8.01% | -7.08% | -7.30 to -6.66% |
| Geth, same hashing | sequence | -4.21% | -4.20% | -4.04% | -4.35 to -4.08% |
| ethrex | sequence | -4.18% | -2.59% | -3.11% | -3.20 to -3.01% |
| Geth | mixed | -8.33% | -8.38% | -8.59% | -8.70 to -7.96% |
| Geth, same hashing | mixed | -3.45% | -3.51% | -3.45% | -3.84 to -3.07% |
| ethrex | mixed | -11.38% | -11.17% | -11.25% | -11.40 to -11.10% |
| Geth | fresh | -8.55% | -4.85% | -5.79% | -6.44 to -6.13% |
| Geth, same hashing | fresh | -5.76% | -3.35% | -4.81% | -4.60 to -4.30% |
| ethrex | fresh | -1.19% | -1.38% | -1.19% | -1.28 to -1.10% |

## Validation and reproducibility

The [source and build instructions](../../evmc/stateful/witness/README.md) describe the opt-in adapters. This study reuses the [earlier Apple binaries](../owned-code-20261217/builds.json) with Geth v1.17.11, ethrex v34.0.0 and [Guillotine d2462d8c](https://github.com/evmts/guillotine/commit/d2462d8c634f966bce325cf2b49dcff12a3a80f7). Later VM changes require a new comparison. This series uses a different warmup and launch threshold from the earlier Apple run. The two studies cannot be paired.

* [Inputs](inputs.json) freeze all 33 block, payload and witness file digests, five executables or libraries, the genesis configuration, code counts and expected block results. I compared the signed transaction bytes against two training archives containing 28,458 and 29,481 transactions. Neither archive intersected the evaluation set. All 1,612 evaluation transactions were unique across the ten scored blocks and warmup. The blocks are development data seen in previous studies.
* The [runner](../../scripts/apple_replay.py) rechecked the input hashes before and after the runs. Each client checked execution against the header. Recorded roots are header values after successful validation. The drivers do not export individual RPC receipts. The audit checks block identity, gas, both roots, transaction counts, witness preparation, execution counts and failures. The Geth host counters distinguish stock and replacement paths. For ethrex the replacement count must match the independently established frame total. Native and interpreter execution are both valid Guillotine routes. A missed code lookup takes the ordinary digest path in the same VM.
* Each group has seven untimed checks, including verification modes that recheck code hashes, followed by 60 timed launches across the five arms. The [ethrex native counts](native.json) for the three smaller groups came from the [EPYC study](../epyc-witness-20261217/README.md). The ten-block total was frozen in qualification. [Checksums](checks.json) include the first 28 [records](samples.jsonl) as a separate digest. Qualification and timing ran in two Python 3.9.6 invocations on macOS. Their monotonic clocks have different origins. The audit checks ordering within each invocation.
* Geth measures database construction, processing, validation and teardown. ethrex measures native stateless validation including the code scope after input decoding. “Including warmup” sums these client timers across every block. Process wall includes launch, file reads, decoding, warmup, all scored blocks and exit.

Run from the repository root with Python 3.9 or later to audit the archive and reproduce the tables.

```sh
python3 scripts/apple_witness.py
python3 -m unittest discover -s scripts -p 'test_*.py'
python3 scripts/render-readme.py | diff - README.md
```

With the original inputs, set `INPUTS` to the directory containing the 11 sets of `HEIGHT.block`, `HEIGHT.json` and `HEIGHT.rlp`. Set `TRAINING` to the directory containing `prior/payloads.jsonl` and `prior-26599502-26599601/payloads.jsonl`. Those large files are external to the archive.

```sh
python3 scripts/apple_witness.py --inputs "$INPUTS" --training "$TRAINING"
```

For a new run on an M3 Max, prepare a fresh directory `RUN` with the eleven input sets and the exact five binaries and genesis file at the paths in `inputs.json`. Keep training archives outside it. First qualify the binaries, then record the qualification digest before running the timed schedule. Rebuilt binaries with different hashes need a separate study manifest.

```sh
set -eu
repo=$PWD
cp results/m3-witness-20261217/inputs.json "$RUN/"
cd "$RUN"
python3 "$repo/scripts/apple_replay.py" --qualify
shasum -a 256 native.json samples.jsonl > qualified.sha
python3 "$repo/scripts/apple_replay.py"
```
