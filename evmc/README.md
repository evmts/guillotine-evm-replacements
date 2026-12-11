# evmone / EVMC

The same C host loads evmone or Guillotine through EVMC ABI v12 and executes
the [Osaka fixtures](../fixtures/osaka.json). It verifies status, gas remaining,
zero refund, and the full return word on every invocation. The fixtures are
pure bytecode and require no host state callbacks. [evmone upstream](https://github.com/ipsilon/evmone)

evmone 0.21.0 is the highest release verified here with Osaka and ABI v12.
The stock EVMC entry point times its per-call analysis. Both evmone modes are
measured and the faster one populates the top-level comparison. Guillotine's
EVMC build enables fusion and Tier 0 admission, and exposes a fixed JIT-off
setting. [evmone 0.21.0 release](https://github.com/ipsilon/evmone/releases/tag/v0.21.0)

## Reproduce

Build pinned Guillotine as described in the [benchmark method](../METHOD.md).
Download the evmone 0.21.0 Linux x86-64 release archive and verify its published
SHA-256 `15eaf7f9955a929f0ac24ede6146699fa4a81698b31d1a44fb22975c729450d0`.
From this directory, run the following commands.

```sh
export GUILLOTINE_SRC_DIR=/absolute/path/to/guillotine-src
make GUILLOTINE_INCLUDE="$GUILLOTINE_SRC_DIR/sdks/c/include"
build/evmc-benchmark /absolute/path/to/libevmone.so.0.21.0 \
  "$GUILLOTINE_SRC_DIR/zig-out/lib/libguillotine_evmc.so" > samples.csv
python3 ../scripts/summarize.py evmc > summary.json
```

## Results

Median of 12 rotated batches of 3,000 EVMC calls, with 2,000 warm-up calls
per variant. Single pinned logical CPU 42 on AMD EPYC 7443P, Ubuntu 24.04.5,
GCC 13.3.0 `-O3`, December 11, 2026. The timing includes release of the EVMC
result.

| Osaka workload | evmone Baseline | evmone Advanced | Guillotine | Speedup vs fastest evmone |
| --- | ---: | ---: | ---: | ---: |
| add-one | 84.17 ns | 556.29 ns | 1,553.31 ns | 0.05× |
| add-chain-64 | 386.27 ns | 1,450.90 ns | 1,740.24 ns | 0.22× |
| add-loop-1024 | 27,305.67 ns | 50,353.14 ns | 8,115.07 ns | 3.36× |

Guillotine library SHA-256 `307c5f47a1432001307201f3b7d2111aa7f153d1114c25bba4cb69d28a54db75`.
[Raw samples](samples.csv)
