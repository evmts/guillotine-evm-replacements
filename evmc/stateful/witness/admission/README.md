# Reproduce the dispatch experiment

This optional patch measures a change in **when** the interpreter prepares executable blocks. The 256-entry EVMC cache normally adds zero calls after the existing repeat-use filter. The trial delays preparation by up to eight more eligible calls. A loop can still trigger promotion. Zero leaves the cold-code filter, per-block publication rules and JIT in place.

## Build on Linux x86-64

Follow the [witness build](../README.md#build-and-check) for Geth, the unmodified engine, the standalone hash library and stock ethrex. Use Zig 0.17.1 with native CPU targeting and Linux shared libraries. Build the [two deferred ethrex binaries](../deferred/README.md) separately. Keep all three Cargo targets separate. Reuse those same host binaries for both policies.

From this directory, set VM to a Guillotine checkout containing the pinned commit and OUT to the absolute build directory. Set HASH to the absolute path of the standalone Linux hash library. Use a fresh probe directory.

```sh
set -eu
here=$PWD
bash ../prepare.sh engine "$VM" "$OUT/probe"
(
    cd "$OUT/probe"
    git apply --no-index --whitespace=error "$here/engine.patch"
    zig build evmc -Dcpu=native -Doptimize=ReleaseFast -Dllvm-jit=false -Dstrip=true -j4
)
lib="$OUT/probe/zig-out/lib/libguillotine_evmc.so"
for mode in 0 8
do
    PORTABLE227="$mode" bash ../check.sh "$lib" "$HASH"
done
```

The [manifest](../../../../results/epyc-admission-20261217/builds.json) identifies the exact prepared and patched source, patch and original binaries. Native code generation depends on the host.

## Run each comparison

Keep the [driver settings and qualification checks](../README.md#qualify-before-measuring). Follow the process order returned by `schedule` in [the verifier](../../../../scripts/admission_witness.py). Each process runs one warmup and its assigned blocks. Give **every attempt**, including a retry after a CPU affinity change, a newly zeroed Geth coverage file. Discard a failed attempt in full.

| Arm | Geth | ethrex |
|---|---|---|
| Default | stock, code mode off | original LEVM |
| Matched | stock, hash mode and standalone provider | deferred LEVM |
| Unmodified | Guillotine, share mode | deferred Guillotine, retain mode |
| Zero | same adapter with probe and PORTABLE227=0 | same adapter with probe and PORTABLE227=0 |
| Eight | same adapter with probe and PORTABLE227=8 | same adapter with probe and PORTABLE227=8 |

For the probe set both GUILLOTINE_EVMC and GUILLOTINE_EVMC_LIB to the absolute path in `lib`. Set PORTABLE227 explicitly. The probe defaults to zero if unset. It writes `POLICY227 0` or `POLICY227 8` to stderr on the first eligible lookup per thread and specialization. Record those lines separately. Require at least one marker for each probe process and verify every marker. Require no markers for the other arms. Preserve the remaining stderr for the ordinary driver checks. A marker establishes that the policy ran somewhere in the process. It cannot count promotions or assign them to a particular block.

Every qualification pass also runs the three Guillotine arms in independent verification mode (Geth verify, ethrex audit). Enable Geth's independent block recheck only during qualification. Reproduce the [recorded results](../../../../results/epyc-admission-20261217/README.md) from the repository root with `python3 scripts/admission_witness.py`.
