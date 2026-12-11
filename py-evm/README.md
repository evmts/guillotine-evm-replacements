# Py-EVM with Guillotine

Py-EVM 0.12.1b1 supports Prague. Ethereum archived the project on September 8, 2025. [Py-EVM archive notice](https://snakecharmers.ethereum.org/sunsetting-support-for-py-evm/) · [Pinned source](https://github.com/ethereum/py-evm/tree/d77aa4a29733aefd73ba0b4d60330d65f8d17250)

[benchmark.py](benchmark.py) supplies a custom computation class through `PragueState.configure` and `PragueVM.configure`. Both engines enter through Py-EVM's `execute_bytecode`. The replacement runs the admitted frame through EVMC Prague, then gives Py-EVM the terminal gas, output, and memory. The two admitted shapes are pure top-level arithmetic calls. Py-EVM handles other frames through its original computation class.

## Run

Use Linux x86-64, CPython 3.12, a C compiler and the [pinned Guillotine build](../METHOD.md). Run from the repository root.

```sh
uv venv --python 3.12 .venv
uv pip install --python .venv/bin/python -r py-evm/requirements.txt
export PYTHON="$PWD/.venv/bin/python"
export GUILLOTINE_SOURCE=/absolute/path/to/guillotine
export GUILLOTINE_EVMC_LIB=/absolute/path/to/libguillotine_evmc.so
py-evm/run.sh --verify
py-evm/run.sh
```

## Benchmark

Both variants run Prague. The [shared bytecode](../fixtures/osaka.json) for these two workloads only uses instructions available by Prague. Both engines verify identical return bytes, terminal memory, execution gas, state root, account balance, nonce, code, a sentinel storage slot, and zero logs and refunds. The timed path includes Py-EVM message and computation setup and, on Guillotine, the in-process call to the ReleaseFast EVMC library. Fusion is enabled, with EVMC's fixed Tier 0 and JIT policies.

On AMD EPYC 7443P Linux x86-64, CPU 36, CPython 3.12.3, the runner alternates engine order for 12 warmup batches and 15 measured batches per workload. Reported values are median nanoseconds per call across measured batches.

| Workload | Py-EVM | Guillotine | Speedup |
| --- | ---: | ---: | ---: |
| `add-one` | 38.14 µs | 17.12 µs | 2.23× |
| `add-loop-1024` | 11,775.52 µs | 25.83 µs | 455.80× |

[Raw paired samples and build identity](results.json)
