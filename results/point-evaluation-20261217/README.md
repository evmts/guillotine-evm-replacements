# Isolating point verification from the EVM swap

**On the Apple M5, replacing the EVM and sharing verified code saved 8.66% in Geth and 5.13% in ethrex with the same verifier on both sides.** On the M3 Max, the corresponding savings were 8.47% and 6.60%. Guillotine won ten of ten pairs in each client on each host. Including process startup and shutdown, the savings were 6.49% and 2.29% on the M5, and 6.79% and 2.59% on the M3 Max. Each pair covers the same ten mainnet blocks with a separate warmup. These are short stateless witness replays. They do not establish a full-node ranking.

The combined result against the original drivers is much larger. First use of EIP-4844 in block 26,608,601 pays for general-purpose setup in the stock clients. On the M5, loading just the existing verification code reduced validation time by 77.92% in Geth and 87.99% in ethrex even with their own EVMs. Removing that block from the same observations leaves just 0.09% and 0.49% savings from the verifier alone. A live node can amortize setup over many blocks.

## Reading the comparisons

[Build and verification instructions](../../evmc/stateful/witness/point/README.md) · [Runner](../../scripts/point_replay.py) · [Independent audit](../../scripts/point_report.py) · [Launch manifest](plan.sha256) · [Binary hashes](point-builds.json) · [Raw M5 observations](m5.jsonl) · [Raw M3 Max observations](m3.jsonl)

Each round launches five fresh processes for each client. The first is a logical baseline. Actual order varies.

| Code | EVM | Point verifier | Driver |
|---|---|---|---|
| control | Client default | Client default | Original frozen witness driver |
| native | Client default | Client default | Driver with proof counters |
| provider | Client default | Voltaire | Driver with proof counters |
| vm | Guillotine with code sharing | Client default | Driver with proof counters |
| combined | Guillotine with code sharing | Voltaire | Driver with proof counters |

* **Same verifier** compares provider to combined. This isolates the integrated engine and code sharing. Both processes load the same standalone verifier on demand.
* **Combined vs original** compares control to combined. It includes all changes, including proof setup.
* **Verifier only** compares native to provider. **VM with client verifier** compares native to vm. **Verifier with Guillotine** compares vm to combined. **Hook overhead** compares control to native, which also captures any build differences.

Tables give the median of each arm in milliseconds and the median paired percentage change. Negative means less elapsed time. Each descriptive 95% interval uses 10,000 paired resamples stratified by launch direction. These resamples measure repeatability on the same inputs. They give no estimate of mainnet workload diversity. The diagnostic table splits the five pairs in each direction, adds the warmup separately and recomputes the change on the other nine blocks from the same processes.

## Apple M5

| Client | Test | Base ms | Trial ms | Change (95% interval) | Wins | Process wall |
|---|---|---:|---:|---:|---:|---:|
| Geth | Same verifier | 328.07 | 299.87 | -8.66% (-9.69 to -8.17%) | 10/10 | -6.49% |
| Geth | Combined vs original | 1484.00 | 299.87 | -79.77% (-79.99 to -79.50%) | 10/10 | -76.98% |
| Geth | Verifier only | 1487.00 | 328.07 | -77.92% (-78.10 to -77.78%) | 10/10 | -75.32% |
| Geth | VM with client verifier | 1487.00 | 1462.73 | -1.78% (-2.57 to -0.81%) | 9/10 | -1.72% |
| Geth | Verifier with Guillotine | 1462.73 | 299.87 | -79.46% (-79.71 to -79.34%) | 10/10 | -76.52% |
| Geth | Hook overhead | 1484.00 | 1487.00 | +0.19% (-0.20 to +0.67%) | 5/10 | +0.36% |
| ethrex | Same verifier | 175.54 | 165.98 | -5.13% (-7.13 to -4.17%) | 10/10 | -2.29% |
| ethrex | Combined vs original | 1466.36 | 165.98 | -88.71% (-88.74 to -88.67%) | 10/10 | -82.67% |
| ethrex | Verifier only | 1461.78 | 175.54 | -87.99% (-88.15 to -87.81%) | 10/10 | -81.94% |
| ethrex | VM with client verifier | 1461.78 | 1454.50 | -0.57% (-1.15 to -0.38%) | 9/10 | -0.58% |
| ethrex | Verifier with Guillotine | 1454.50 | 165.98 | -88.61% (-88.72 to -88.50%) | 10/10 | -82.39% |
| ethrex | Hook overhead | 1466.36 | 1461.78 | -0.11% (-0.45 to +0.63%) | 6/10 | +0.04% |

| Client | Test | Base first | Trial first | With warmup | Other nine blocks |
|---|---|---:|---:|---:|---:|
| Geth | Same verifier | -8.58% | -8.75% | -7.95% | -8.74% |
| Geth | Combined vs original | -79.76% | -79.79% | -79.38% | -8.21% |
| Geth | Verifier only | -77.94% | -77.87% | -77.59% | -0.09% |
| Geth | VM with client verifier | -1.29% | -1.79% | -1.63% | -8.37% |
| Geth | Verifier with Guillotine | -79.31% | -79.48% | -79.03% | +0.54% |
| Geth | Hook overhead | +0.73% | -0.23% | +0.19% | +0.30% |
| ethrex | Same verifier | -4.31% | -5.95% | -4.07% | -5.16% |
| ethrex | Combined vs original | -88.61% | -88.78% | -88.48% | -6.33% |
| ethrex | Verifier only | -88.01% | -87.98% | -87.87% | -0.49% |
| ethrex | VM with client verifier | -0.62% | -0.56% | -0.45% | -5.85% |
| ethrex | Verifier with Guillotine | -88.53% | -88.63% | -88.36% | -0.65% |
| ethrex | Hook overhead | +0.00% | -0.14% | -0.11% | +0.28% |

## Apple M3 Max

| Client | Test | Base ms | Trial ms | Change (95% interval) | Wins | Process wall |
|---|---|---:|---:|---:|---:|---:|
| Geth | Same verifier | 552.38 | 506.12 | -8.47% (-8.99 to -7.78%) | 10/10 | -6.79% |
| Geth | Combined vs original | 2710.24 | 506.12 | -81.37% (-81.50 to -81.17%) | 10/10 | -79.06% |
| Geth | Verifier only | 2711.25 | 552.38 | -79.62% (-79.77 to -79.39%) | 10/10 | -77.51% |
| Geth | VM with client verifier | 2711.25 | 2661.76 | -1.70% (-2.01 to -1.56%) | 10/10 | -1.50% |
| Geth | Verifier with Guillotine | 2661.76 | 506.12 | -81.00% (-81.14 to -80.90%) | 10/10 | -78.73% |
| Geth | Hook overhead | 2710.24 | 2711.25 | -0.08% (-0.30 to +0.26%) | 5/10 | -0.14% |
| ethrex | Same verifier | 311.93 | 292.00 | -6.60% (-7.78 to -5.38%) | 10/10 | -2.59% |
| ethrex | Combined vs original | 2742.49 | 292.00 | -89.36% (-89.41 to -89.29%) | 10/10 | -84.09% |
| ethrex | Verifier only | 2739.99 | 311.93 | -88.62% (-88.86 to -88.51%) | 10/10 | -83.66% |
| ethrex | VM with client verifier | 2739.99 | 2725.80 | -0.61% (-0.72 to -0.01%) | 8/10 | -0.28% |
| ethrex | Verifier with Guillotine | 2725.80 | 292.00 | -89.30% (-89.39 to -89.23%) | 10/10 | -84.04% |
| ethrex | Hook overhead | 2742.49 | 2739.99 | -0.09% (-0.19 to +0.09%) | 5/10 | +0.08% |

| Client | Test | Base first | Trial first | With warmup | Other nine blocks |
|---|---|---:|---:|---:|---:|
| Geth | Same verifier | -7.94% | -8.53% | -7.81% | -8.62% |
| Geth | Combined vs original | -81.43% | -81.26% | -81.07% | -9.19% |
| Geth | Verifier only | -79.61% | -79.66% | -79.42% | -1.12% |
| Geth | VM with client verifier | -1.76% | -1.65% | -1.58% | -8.78% |
| Geth | Verifier with Guillotine | -80.96% | -81.03% | -80.71% | -0.40% |
| Geth | Hook overhead | -0.28% | +0.06% | -0.10% | -0.81% |
| ethrex | Same verifier | -7.07% | -5.29% | -5.56% | -6.83% |
| ethrex | Combined vs original | -89.45% | -89.31% | -89.13% | -7.66% |
| ethrex | Verifier only | -88.64% | -88.59% | -88.53% | -0.42% |
| ethrex | VM with client verifier | -0.61% | -0.60% | -0.49% | -7.17% |
| ethrex | Verifier with Guillotine | -89.35% | -89.28% | -89.10% | -0.77% |
| ethrex | Hook overhead | -0.20% | +0.02% | -0.08% | -0.52% |

## Checks and limitations

Each host runs 24 qualifications and 100 timed processes. For each client, each of the five configurations occurs twice in each position and immediately follows each other configuration twice. Validation sums the ten block timers after the independent warmup. Process wall also includes startup, input handling, the warmup, output and exit. Every timed process starts with a cold verifier. Nothing is loaded on its behalf before launch.

The [original manifest](../m3-witness-20261217/inputs.json) binds blocks, clients, genesis and two training windows. We rechecked the 33 warmup and 1,579 scored signed transactions for uniqueness and byte disjointness from 57,939 prior transactions. Both windows are excluded from the drivers. The blocks were used in earlier development measurements, including to locate the first-proof cost. A new held-out sequence and sustained full-node tests are still needed.

The runner checks block identity, state and receipt roots, gas and transaction counts. Geth reconciles coverage and executed frames for every block. The ethrex replacement checks per-block code accesses and process-wide frames. Each ten-block replacement process accounts for 14,251 scored frames and 36 warmup frames. The stock ethrex control reports validation output without replacement counters. No mixed-engine fallback is permitted. Interpreted Guillotine frames count as Guillotine execution. All ten-block runs with proof counters report one accepted proof. Qualification checks both verifiers together. The three shorter qualification panels report zero proof calls. The original control has no proof counters.

The measurements use the exact [previous M3-built VM](../apple-engine-20261217/m3/observations.json). The driver builds used Go 1.27.4 and Cargo 1.100.0. Zig 0.17.1 targets Apple M3. The M5 ran on battery. The original ethrex bridge object used the 26.5 SDK with deployment target 26.0. The remaining C objects used SDK 15.4 with target 15.0. Recompiling the bridge at the latter target changed three bytes in its Mach-O build version. The original target reproduced its hash. The new standalone verifier reproduced byte for byte.

From the repository root, run the following checks. The second invocation additionally rechecks the original archives. Supply the directories containing the eleven witness triples and the two prior payload streams respectively.

```sh
python3 scripts/point_report.py
python3 scripts/point_report.py --inputs "$WITNESSES" --training "$TRAINING"
python3 -m unittest discover -s scripts -p 'test_point_replay.py'
```
