# ethrex

[Linux mainnet witness comparisons and raw validation records](../results/epyc-witness-20261217/README.md) cover the opt-in stateful driver.

See the [stateful v34 transaction measurements](stateful/results/m3-20261215/README.md) for the 14-workload guillotine-ethrex comparison.

## v33 example

The v33.0.0 fork adds a per-VM runner to LEVM's top-level Osaka frame
dispatcher. The example wires it to Guillotine for two allowlisted, zero-value
arithmetic contracts. The same ethrex transaction path handles admission,
account state, gas accounting and finalization in both modes. The runner
uses a persistent native handle with the C ABI's extra intrinsic gas allowance
and checks the resulting frame gas against the fixture. [Pinned fork source](https://github.com/evmts/ethrex/tree/d2773095a552db559c447dea387f3b7611cbdb41) · [ethrex v33.0.0](https://github.com/lambdaclass/ethrex/tree/11c42e2d1a0a23bee601f949a3ce3e5ed58d8bbe)

## Reproduce

Populate `ethrex/upstream` by running `python3 scripts/checkout-forks.py ethrex`
from the repository root. Build pinned Guillotine as described in the
[benchmark method](../METHOD.md). From this directory, use Rust 1.99.0 and a
C compiler. The loader example is for Linux.

```sh
export GUILLOTINE_SRC_DIR=/absolute/path/to/guillotine-src
export GUILLOTINE_INCLUDE="$GUILLOTINE_SRC_DIR/sdks/c/include"
export GUILLOTINE_LIB_DIR="$GUILLOTINE_SRC_DIR/zig-out/lib"
export LD_LIBRARY_PATH="$GUILLOTINE_LIB_DIR${LD_LIBRARY_PATH:+:$LD_LIBRARY_PATH}"
cargo +1.99.0 build --release --locked
target/release/guillotine-ethrex-example --check
target/release/guillotine-ethrex-example > samples.csv
python3 ../scripts/summarize.py ethrex > summary.json
```

## Results

Median of 12 rotated batches of 1,000 transactions after 500 warm-up
transactions per variant. Timing includes resetting the in-memory state,
creating the LEVM instance and running its transaction path. Single pinned
logical CPU 42 on AMD EPYC 7443P, Ubuntu 24.04.5, December 11, 2026.

| Osaka workload | LEVM | Guillotine fused Tier 1 | Guillotine native Tier 2 | Best speedup |
| --- | ---: | ---: | ---: | ---: |
| add-chain-64 | 2.231 µs | 3.098 µs | 3.125 µs | 0.72× |
| add-loop-1024 | 41.296 µs | 9.489 µs | 3.898 µs | 10.59× |

All variants matched output, gas used and charged, zero logs, and caller
balance and nonce. Total gas was 21,542 for the chain and 60,075 for the loop.
Tier 2 recorded native frames with zero compile failures. Guillotine library
SHA-256 `d50b54f6f333711eca548f367171c2d8b3131a54295f986a708a8f0de23b83e1`.
[Raw samples](samples.csv)
