# Linux x86_64 Build, Qualification, and EXPB Readiness Guide

This document provides exact, reproducible commands and resource requirements to build, qualify, profile (prior-only), and benchmark the stateful Nethermind + Guillotine integration on Linux x86_64.

> **Evidence boundary:** Local development checks ran on macOS arm64 (Apple Silicon) against synthetic native hosts and in-memory Nethermind `WorldState` + `FootprintRecorder` harnesses. They verify ABI, consensus parity, `FootprintRecorder` non-opaqueness, cooperative cancellation, and multi-threaded worker isolation, **not** Linux x86_64 EXPB wall-clock speedups. No EXPB speedup claims may be published until fair full Linux x86_64 benchmarks complete on scored blocks `26,608,030..26,609,029`.

---

## 1. Pinned Upstream Sources & Toolchain Requirements

All references are recorded in [`stateful/pins.json`](stateful/pins.json):

| Component | Upstream Pin |
|---|---|
| Guillotine | [`https://github.com/evmts/guillotine.git`](https://github.com/evmts/guillotine.git) @ `d2462d8c634f966bce325cf2b49dcff12a3a80f7` |
| Nethermind | [`https://github.com/NethermindEth/nethermind.git`](https://github.com/NethermindEth/nethermind.git) @ `8b187c8ce01590ea60cfae0aa6cc0665bb70c74e` (v2.3.0) |
| Native toolchain | Zig `0.17.1`, stable Rust + Cargo (for `bn254_wrapper` and Voltaire primitives), C compiler (`cc`) |
| Managed toolchain | .NET SDK `11.0.101` (`linux-x64`), Python `3.10+` |
| Prior-only PGO + BOLT (optional) | LLVM `23` (`clang`, `llvm-dis`, `llvm-profdata`, `llvm-bolt`, `merge-fdata`, `llvm-readelf`, `libclang_rt.profile`) |

### Linux Host Resource Needs

- **Architecture:** Linux `x86_64` (e.g., Intel Xeon 8581C / AMD EPYC, AVX2/AVX-512 supported).
- **CPU / RAM for build + qualification tests:** ≥ 4 vCPU, ≥ 16 GiB RAM, ≥ 20 GiB free disk.
- **CPU / RAM / Storage for full EXPB mainnet replay:**
  - ≥ 16 vCPU (matching Nethermind EXPB runner topology), ≥ 32–64 GiB RAM.
  - Staged Nethermind FlatDB mainnet pre-state snapshot positioned cleanly before prior block `26,607,930` (plus private writable copy/reflink clone per run; NVMe/XFS or Btrfs reflink recommended for fast clean clones).
  - Verified official Engine API payload corpus covering:
    - **Prior-only training / qualification window:** `26,607,930..26,608,029` (100 blocks, strictly disjoint from scored range).
    - **Scored EXPB benchmark window:** `26,608,030..26,609,029` (1,000 blocks, never used for PGO, BOLT, tuning, or prefill).

---

## 2. Step-by-Step Linux x86_64 Reproduction Commands

Run from the root of a clean checkout of `evmts/guillotine-evm-replacements`:

### 2.1 Clone Pinned Upstream Sources (Optional; Scripts Also Support Direct Tarball Fetch)

```bash
export GUILLOTINE_SOURCE="$PWD/.cache/guillotine"
git clone https://github.com/evmts/guillotine.git "$GUILLOTINE_SOURCE"
git -C "$GUILLOTINE_SOURCE" checkout d2462d8c634f966bce325cf2b49dcff12a3a80f7
```

### 2.2 Build `libguillotine_stateful.so` and Run Native + Managed Verification Suites

```bash
export BUILD_JOBS=4
unset GUILLOTINE_NO_KECCAK_CACHE

# 1. Build ReleaseFast non-LLVM two-layer JIT shared library + run Zig unit tests
nethermind/stateful/build-native.sh --test

# 2. Verify all native ABI (v3+v4), 11 adversarial suites, worker lifecycle, and
#    real .NET Osaka/BPO2 parity (108 runs), FootprintRecorder non-opaque checks,
#    cooperative cancellation (-8), and 256-run multi-threaded concurrency checks
nethermind/stateful/tests/run-all.sh
```

Verify that x86_64 Tier 2 JIT compiled and executed native frames (`native > 0`, `failures == 0`, `nm_no_llvm_v1() == 1`, Keccak cache `131072` entries / `max_input_len = 87`).

### 2.3 Publish Full Linux `Nethermind.Runner` Node + `libguillotine_stateful.so`

```bash
export BUILD_JOBS=4
export NODE_OUT_DIR="$PWD/nethermind/stateful/.build/node-linux-x64"
nethermind/stateful/build-node.sh
```

Verify exported symbols and zero runtime LLVM dependency:

```bash
(
    dynamic=$(readelf -d "$NODE_OUT_DIR/libguillotine_stateful.so") || exit 1
    if grep -qi llvm <<<"$dynamic"; then
        echo "ERROR: runtime LLVM dependency" >&2
        exit 1
    fi
    echo "OK: no runtime LLVM"
)
nm -gD "$NODE_OUT_DIR/libguillotine_stateful.so" | grep -E 'nm_(new|free|execute_osaka_v3|execute_osaka_v4|stats_v1|keccak_state|no_llvm_v1)'
```

---

## 3. Prior-Only Linux PGO + BOLT (`26,607,930..26,608,029` ONLY)

> **Strict Benchmark Integrity Rule:** PGO and BOLT profiles **MUST** be collected exclusively on prior blocks `26,607,930..26,608,029`. Never collect profiles, tune admission thresholds, or prefill caches from scored blocks `26,608,030..26,609,029`.

### Stage 1: Build Control & PGO-Instrumented DSOs

```bash
export LLVM_BIN=/path/to/llvm23/bin
export PGO_WORK="$PWD/nethermind/stateful/.build/pgo-bolt"
nethermind/stateful/build-linux-pgo-bolt.sh compile "$PGO_WORK"
```

### Stage 2: Collect Prior-Only PGO Profiles (`26,607,930..26,607,979`) and Prepare BOLT DSO

Copy `$PGO_WORK/pgo-train/lib/libguillotine_stateful.so` into an isolated node copy, clone the pre-`26,607,930` FlatDB snapshot, and replay prior blocks `26,607,930..26,607,979` with:

```bash
export NM_MAINNET_ARM=guillotine
export NM_FULL=1
export LLVM_PROFILE_FILE="$PGO_WORK/profraw/engine-%p.profraw"
export LD_LIBRARY_PATH="$NODE_DIR"
```

Then merge and build the PGO + BOLT-instrumented DSO:

```bash
nethermind/stateful/build-linux-pgo-bolt.sh pgo-bolt-prep "$PGO_WORK" "$PGO_WORK/profraw"
```

Rerunning this stage deletes `profile.*.fdata` from `$PGO_WORK`, because those profiles describe the previous input library. Copy any you want to keep first.

### Stage 3: Collect Prior-Only BOLT Profiles (`26,607,980..26,608,029`) and Emit Final DSO

1. Advance a fresh clone through unprofiled prefix blocks `26,607,930..26,607,979` using `$PGO_WORK/pgo/lib/libguillotine_stateful.so`.
2. Switch to `$PGO_WORK/bolt-train/lib/libguillotine_stateful.so` and replay prior blocks `26,607,980..26,608,029` (writing `profile.*.fdata` into `$PGO_WORK`).
3. Apply BOLT and verify the final DSO:

```bash
nethermind/stateful/build-linux-pgo-bolt.sh bolt-apply "$PGO_WORK" "$PGO_WORK"
```

Final optimized DSO path: `$PGO_WORK/final/lib/libguillotine_stateful.so`.

---

## 4. Prior-Only Consensus Parity & Attribution Gate (`26,607,930..26,608,029`)

Before running the scored range, replay `26,607,930..26,608,029` on identical fresh snapshot clones for both arms:

- **Stock arm:** `NM_MAINNET_ARM=stock NM_FULL=0`
- **Guillotine arm:** `NM_MAINNET_ARM=guillotine NM_FULL=1` (with `NM_TEST_COVERAGE` and `NM_DIRECT_STATS` enabled ONLY during this untimed qualification pass — unset both during timed scored runs!)

Required gates before scoring:
1. Bit-for-bit identical block hashes, state roots, receipt roots, gas used, and logs blooms across all 100 prior blocks (`26,607,930..26,608,029`).
2. `NM_DIRECT_STATS` writes a 24-element JSON array. Using the [index table](stateful/README.md#native-stats-array), confirm: `[0] keccak_entries == 131072`, `[1] keccak_max_len == 87`, `[2] fusion == 1`, `[3] cold_tier0 == 1`, `[4] tier2 == 1`, `[5] tier3_llvm == 0`, `[18] compile_failures == 0`, `[15] native_frames > 0`.
3. Capture `FootprintRecorder` / `BlockCachePreWarmer` handoff metrics (`accepted`, `missing`, `rejected`, receipt dispatch frames) and `perf` breakdown on prior blocks only.

---

## 5. Fair Scored EXPB Run (`26,608,030..26,609,029`)

1. Unset `NM_TEST_COVERAGE`, `NM_DIRECT_STATS`, `LLVM_PROFILE_FILE`, and `GUILLOTINE_NO_KECCAK_CACHE`.
2. Use identical Nethermind CLI flags, identical pre-`26,608,030` FlatDB snapshot clones, identical normal prewarming concurrency, and identical startup settings (`--Init.EvmWarmupEnabled=false --Init.PipelineWarmupEnabled=false` or official EXPB defaults equally on both arms — no extra warmup or prefill).
3. Run alternating paired rotations (`stock` vs `guillotine`, e.g., 3 independent cold rotations each), verifying exact block hashes and receipts after each rotation.

---

## 6. Current Readiness Status

- **Source & Patches:** Ready — pinned against `evmts/guillotine@d2462d8c` and `NethermindEth/nethermind@8b187c8c`, zero personal paths, zero generated binaries, zero runtime LLVM.
- **Local Verification (macOS arm64, Zig 0.17.1, .NET 11.0.101):**
  - Native Zig unit tests (`test-stateful`), ABI v3+v4 (`abi.py`), 11-suite adversarial (`test_adversarial.py`), worker lifecycle/concurrency (`test_lifecycle.py`), and 57-group balance parity: verified.
  - Managed Nethermind 2.3.0 compilation (`Nethermind.Evm` + `Nethermind.Consensus`), 108-run Osaka/BPO2 state-root parity (`ManagedParity`), 14 real `FootprintRecorder` non-opaque checks, cooperative mid-execution cancellation (`-8` -> `OperationCanceledException` + snapshot rollback + worker reuse), and 256-run multi-threaded concurrency: verified (exact latest run logs tracked in coordinator `STATUS.md`).
- **Remaining Linux-Only Work:**
  1. Execute `tests/run-all.sh` and `build-node.sh` on Linux `x86_64` to validate x86_64 Tier 2 JIT `inline_storage = true` codegen.
  2. Run prior-only (`26,607,930..26,608,029`) full-node parity, `FootprintRecorder` handoff attribution, and LLVM 23 PGO/BOLT regeneration.
  3. Execute fair alternating scored EXPB rotations on `26,608,030..26,609,029` before publishing any mainnet performance numbers.
