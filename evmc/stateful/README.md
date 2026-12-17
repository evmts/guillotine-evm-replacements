# Stateful EVMC build and bytecode reuse

This directory recreates the shared EVMC v12 benchmark library from a pinned
Guillotine revision. It is a build input for clients loading the stateful
library. Building it does not switch any running node. The separate managed
Nethermind integration and Guillotine-native ZEVM have their own entry points.

The [opt-in witness build](witness/README.md) lets Geth and ethrex share
verified contract code with one engine during a single block replay.

The control and reuse variants use the same stateful writeback, adaptive execution, fusion,
Keccak opcode cache, limits and counters. The control computes a fresh Keccak
digest per hosted frame. The default variant reuses a digest only after checking
the full executable byte sequence. Both variants are built from the same base
and differ only by `reuse.patch` and `evmc_digest.zig`.

### Storage across call barriers

A barrier publishes pending changes and invalidates all cached storage slots.
Within the same frame, the next segment reuses the allocation. Its first four
slots stay inline. For a larger segment the index starts with at most 512
cells to clear, even after a large burst of writes. If the segment exceeds
that capacity it rehashes live entries into the full table. Dirty bits stay
at the end of the allocated table so expansion preserves pending writes.
The allocation is freed when the frame resets.

## Build

Use Bash, Git, Zig 0.17.1, the Rust toolchain required by Guillotine, and the
usual native dependencies for the pinned revision. The first argument is an
existing `evmts/guillotine` clone containing commit
`d2462d8c634f966bce325cf2b49dcff12a3a80f7`. The script exports a new tree
from that commit, excluding any local modifications. Choose an output path
outside an existing Git checkout. The build uses normal compiler optimizations
and disables Guillotine's research LLVM runtime JIT.

```bash
here=$PWD/evmc/stateful
out=$(mktemp -d)
for mode in control reuse; do
    "$here/prepare.sh" "$GUILLOTINE_REPO" "$out/$mode" "$mode"
    (cd "$out/$mode" && zig build evmc -Doptimize=ReleaseFast -Dllvm-jit=false -Dstrip=true)
done
zig test "$here/evmc_digest.zig"
zig test "$out/reuse/src/writeback.zig"
```

Use the same stripping setting for both sides of a library comparison.
Stripping reduces the symbol data loaded on first use. Keep symbols in
separate builds for profiling and record the hash of each timed library.
The [first checkout test](../../c-stateful/README.md#first-vm-checkout)
isolates this cost for the C bridge.

## Correctness and local measurements

Use the [EVMC 12.1.0 source](https://github.com/ethereum/evmc/tree/v12.1.0)
for its C loader and C++ mock host. Run from the same shell with the cache
bypass variable unset. Each process starts a fresh VM. Six alternating pairs
per case check output, gas, native frame counts and storage effects and emit
JSON Lines. The storage and account suites check nested execution, reversions,
refunds, concurrent entry and account liveness first.

```bash
"$here/test/build.sh" "$EVMC_REPO" "$out/test"
suffix=so
if [[ $(uname) == Darwin ]]; then suffix=dylib; fi
python3 "$here/test/compare.py" "$out/test" \
    "$out/control/zig-out/lib/libguillotine_evmc.$suffix" \
    "$out/reuse/zig-out/lib/libguillotine_evmc.$suffix"
```

These are adapter diagnostics. A client result requires a separate full replay
with verified loaded-library hashes, zero fallback, matching canonical roots,
gas and receipts, and identical workload, resource and timing rules. Train
PGO and BOLT only on disjoint preceding blocks. Keep the time to populate the
cache in the measured run. Report cold and single-use cases alongside hits.

### Optional workspace reuse

Pass `workspace` as the third argument to `prepare.sh` to apply
`workspace.patch` on top of `reuse`. Run `zig test evmc_workspace.zig`
from this directory. Build the library with the same options and compare
it against `reuse` to isolate this change. Record the exact variant and
library hash for each run.

This experiment retains up to eight idle scratch allocations per worker.
Each allocation has space for a VM, host database and two root stacks.
The VM and database are initialized and destroyed on every use. Only
the backing memory is recycled. The outer call holds the existing cache
lock until cleanup. Synchronous reentry checks out a distinct region.
Contention and fork or fusion mismatches use private allocations. A worker
releases retained memory on cache replacement or destruction. The storage
test exercises deeper recursion than the retained capacity and alternates
successful and reverting child frames across Prague and Osaka.

### Optional initialized frame reuse

Pass `frame` to apply `frame.patch` after `workspace`. This experiment keeps
up to 32 initialized workspaces per saved cache, resets message state
after writeback, and allocates the local database on first use. The native
bridge uses direct hosted storage, balance and code queries. This mode
does not change the default build. Compare it with `workspace` on the same
revision, toolchain, real precompiles and optimization flags.

After the hashed entry point is installed, `prebound.patch` lets hosted
calls reuse the workspace’s root stack and bind the host directly. A nested
call takes its own workspace. Switching entry points resets shared memory
before the next message can read it. The digest cache stops using generation
hints at saturation. The JIT skips repeated cold lookups only when the
asynchronous compiler is inactive and the cache policy allows it.

For hosted calls whose first opcode is STOP and whose code is below the
JIT size threshold, the owning thread can return the full frame gas
without taking a workspace. Digest lookup and frame accounting still run.
EVMC CREATE and CREATE2 messages, eager compilation and contended execution
use the regular path.

From this directory, with two distinct shared library paths, run

```bash
test/prepare.sh "$GUILLOTINE_REPO"
zig test "$out/frame/src/evmc_workspace.zig"
(cd "$out/frame" && zig build test-evmc -Dllvm-jit=false)
(cd "$out/frame" && zig build test-jit -Dllvm-jit=false)
zig build-exe test/frames.zig -O ReleaseSafe -lc -femit-bin="$out/frames"
"$out/frames" "$workspace_lib" "$frame_lib"
python3 test/compare.py "$tools" "$workspace_lib" "$frame_lib" --pairs 8
```

The Zig diagnostic first checks transient storage against explicit expected
values in each library. It seeds a nonzero slot, writes twice, and checks
success, revert, out-of-gas and static execution. Journaled calls use the
host snapshot path. With journaling disabled the engine must restore the
original value itself. The separate `TRANSIENT_PASS` count excludes the
raw host comparisons that follow.

The differential suite compares results and host state across forks, checks
native execution counts and exercises recursion, host changes and concurrent
calls. Its per-frame times exclude node state management. Keep the full
client replay and root checks separate before adopting the variant.

## Ownership and limits

Each existing saved dispatch allocation owns 64 sets of four slots with
least-recently-used eviction within a set. The cache reserves 6 MiB for code
per active worker plus metadata. Only inserted bytes are copied. The caller
retains its input and can replace it immediately after the call. An address,
prefix, sampled fingerprint or hash hint alone can never authorize a hit.
Changing bytes in the same buffer forces an exact comparison or a miss.
The digest has no dependence on world state, storage, subcall success, or
fork-specific analysis. No storage entries survive the frame.

VM ownership serializes mutation. Synchronous reentry can use the same cache
because lookup and insertion never call the host. A contending worker hashes
directly. A fork or fusion change frees the saved allocation and its contents.
VM teardown does the same. Native CREATE/CREATE2, empty inputs, hostless calls
and oversized code retain their existing paths. Hosts that pass initcode as
CALL receive the same exact-byte identity check as for any CALL.

### Storage writeback

With writeback enabled, a segment holds up to four slots for a single owner
inline. The first access obtains the original value, current value and warmth
from the host. Repeated accesses use that entry, including writes made in the
segment. Larger segments use an indexed allocation. A second owner adds an
address array. Lookups compare the full key and owner.

A dirty bit records whether a slot differs from its value at segment entry.
Restoring that value removes the pending write. A successful flush visits
dirty slots in first-access order, grouping at most 64 records per batch for
one owner. Hosts without a batch callback receive individual writes. A child
call or creation starts a new segment so the parent observes committed child
changes and the host can roll back nested effects. A segment can reuse
allocation capacity across barriers. Cached values expire at every flush.

Stateful hosts must provide the complete EVMC host interface and journal all
reversible effects. In host-journal mode, the client owns the checkpoint and
must restore it on failure. The optional writeback extension publishes dirty
values before nested calls and on success. Each client still owns fork
selection, transaction validation, precompiles and deployment accounting.
Use an adequate native worker stack and validate the maximum call depth in
each embedding client before using a new binary.
