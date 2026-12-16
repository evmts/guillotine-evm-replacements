# Stateful Go calls on Apple M5

Guillotine beat stock by median in all seven Geth workloads and six of seven Erigon workloads. On Erigon, Repeated16KiB took 515.5 ns per call versus 446.2 ns for stock. The contract executes a short constant return followed by unused padding. This exposes the cost of crossing the host boundary. The nested 16 KiB case on Geth won only five of eight pairs.

These December 15, 2026 measurements cover synthetic in-memory Osaka runtime calls on macOS arm64. They exclude block import, disk I/O and consensus. They cannot rank full nodes. The bridge requested fusion and JIT with GOMAXPROCS=2. The counters identify the engine for each frame, without distinguishing native and interpreted execution inside Guillotine.

## Data and controls

[Samples](samples.csv) include the unmodified 96-byte coverage counters in hexadecimal and the launch position within each round. [SHA-256 hashes](sha256.json) identify the three test executables, shared library and ERC-20 fixture. Each arm used a fresh process per workload, a warmup before resetting the timer and 10,000 timed calls. Frame totals include setup, warmup and Go calibration. Each arm recorded 2,080,672 frames and zero frames in the opposite engine bank. The [index generator](../../../scripts/render-readme.py) checks coverage, exact call counts, order and completeness before computing medians.

- Geth v1.17.11 used the [base adapter](https://github.com/evmts/guillotine-evm-replacements/commit/9f2a01ab8a5f22b6abac9c62d970b412025806c1). Stock and Guillotine alternated first position.
- Erigon v3.8.3 used both that base and the [serial root adapter](https://github.com/evmts/guillotine-evm-replacements/commit/5af44799bec4a20c3a4e9fa9e07a46b5b743e36d). The index pairs stock and Guillotine from the same root build. Both base arms are retained as controls. Each round rotated base stock, base Guillotine, root stock and root Guillotine by one position. Rounds five through eight reversed the corresponding first four orders. Each arm occupied each position twice.

The machine passed five CPU-load checks before each suite. A source copy overlapped part of the Erigon run. All samples remain included. The serial root adapter improved Guillotine medians over the base in both halves for all workloads. Small differences may reflect background activity.

## Reproduction

Follow the [Geth](../../../geth/stateful/README.md) and [Erigon](../../../erigon/stateful/README.md) preparation instructions with tests enabled and the same [EVMC frame library](../../../evmc/stateful/README.md). Run each adapter verification before compiling the runtime test binaries. Use the [paired runner](../../../scripts/go-stateful-pairs.py) with eight rounds and 10,000 iterations for a two-arm comparison. For the four-arm comparison, run the same sample and coverage checks with the two Erigon binaries in the recorded position order. Regenerate the repository index with `python3 scripts/render-readme.py > README.md`.
