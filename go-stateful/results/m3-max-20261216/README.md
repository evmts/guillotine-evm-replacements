# Stateful Go calls on Apple M3 Max

Guillotine won 84 of 84 Geth pairs and 80 of 84 Erigon pairs. Treat Erigon Repeated16KiB as a near tie. Its median paired speedup was 1.0068× with 8 wins in 12 pairs. This small difference could reflect background load. The [earlier M5 run](../m5-20261215/README.md) used different adapters, hardware and iteration counts. Comparing these two tables cannot isolate the effect of an adapter change.

These synthetic Osaka calls ran on macOS arm64. They measure the in-memory client runtime, excluding network, disk, block import and consensus. They do not establish full-node throughput or a mainnet ranking.

## Inputs

The [hashes](sha256.json) identify the test binaries, EVMC shared library, ERC-20 fixture, paired runner and local launch scripts. The [samples](samples.csv) preserve all 504 timings with their original 96-byte frame counters. Each client used three arms.

- Geth v1.17.11 used `base.test` as the control and `create.test` with the [merged Geth adapter](https://github.com/evmts/guillotine-evm-replacements/commit/63d4dac7349646700b8903dfd89db198fb4d0a30) as the new build. Six extra creation tests were verified separately. The parity comparison across builds normalized a one-line shift in Go test source locations.
- Erigon v3.8.3 used `prior17.test` as the control and `checked17.test` with the [merged Erigon adapter](https://github.com/evmts/guillotine-evm-replacements/commit/67ea530b5f8b21598395ca449472d6cd99b5a36f) as the new build.
- Stock ran in the new binary in even rounds and the control binary in odd rounds, numbered from zero. Both Guillotine arms used the same library. Each process requested fusion and JIT, with GOMAXPROCS=2. Host counters identify the engine and nesting level. They cannot distinguish native and interpreted frames within the library.

## Reproduction and validation

Use the [Geth](../../../geth/stateful/README.md) and [Erigon](../../../erigon/stateful/README.md) preparations with tests enabled. Build the runtime test executables and run the [paired runner](../../../scripts/go-stateful-pairs.py) qualification on each binary before timing. The experiment used the runner's sample, timing and frame checks with this schedule.

1. Enumerate permutations of stock, base Guillotine and new Guillotine in that order using Python itertools. Append the reverse of the six-permutation list. Each arm occupies each launch position four times.
2. Before each round wait for aggregate CPU load at or below 65% of one core. The shared host was not isolated during each round. Reverse the workload list in odd rounds.
3. Run each arm in a fresh process for each workload with 30,000 timed iterations. Record nanoseconds per call and both coverage banks. Counts include setup, warmup and Go calibration. Check all input hashes again after the run.
4. Run `python3 scripts/render-readme.py` from the repository root. The generator validates both controls, launch positions, complete rounds, zero opposite-engine counts and exact root and nested counts. Each arm recorded 9,361,008 frames per client. Divide stock time by new Guillotine time within each pair, then take the median. The same-binary column restricts that calculation to even rounds.
