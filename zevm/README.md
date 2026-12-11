# ZEVM

ZEVM exposes both Guillotine and Guillotine Mini through its built-in execution backend interface. Select the backend at build time. Native 64-bit builds support the full Guillotine backend. [Backend implementation](https://github.com/evmts/zevm/blob/f7218e574de5219de462cca24d3dbfd201b3acd6/src/evm_backend.zig)

```sh
jj git clone https://github.com/evmts/zevm.git zevm-src
jj -R zevm-src new f7218e574de5219de462cca24d3dbfd201b3acd6
# From the ZEVM checkout root, use Zig 0.15.2.
bash tools/checkout-native.sh --with-guillotine
zig build -Doptimize=ReleaseFast -Devm-backend=guillotine
zig build -Doptimize=ReleaseFast -Devm-backend=guillotine-mini
zig build bench-evm-guillotine-vs-mini -Doptimize=ReleaseFast -Devm-backend=guillotine
```

## Upstream benchmark

ZEVM's harness checks success, gas remaining, and output before timing both backends under Prague rules. The full Guillotine arm uses ZEVM's reusable EVM, and the Mini arm uses its ordinary execution entry point. [Benchmark source](https://github.com/evmts/zevm/blob/f7218e574de5219de462cca24d3dbfd201b3acd6/bench/evm-exec/guillotine_vs_mini.zig)

These p50 measurements come from ZEVM's December 3, 2026 upstream archive, built with Zig 0.15.2 in ReleaseFast mode. The capture records timings and build mode. [Published samples](https://github.com/evmts/zevm/blob/f7218e574de5219de462cca24d3dbfd201b3acd6/bench/cross-client/results/2026-12-03-ship/guillotine-vs-mini.txt)

| Upstream case | Guillotine Mini | Guillotine | Speedup |
| --- | ---: | ---: | ---: |
| `fib_1000` | 35.04 µs | 14.23 µs | 2.46× |
| `keccak_loop_128` | 59.44 µs | 28.88 µs | 2.06× |
| `sload_sstore_64` | 53.31 µs | 8.76 µs | 6.09× |
| `erc20_transfer` | 6.867 ms | 4.900 ms | 1.40× |
| `snailtracer` | 31.402 ms | 22.829 ms | 1.38× |
