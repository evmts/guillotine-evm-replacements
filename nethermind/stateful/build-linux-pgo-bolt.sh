#!/usr/bin/env bash
# Portable Linux x86_64 prior-only PGO + BOLT pipeline for libguillotine_stateful.so.
#
# Usage:
#   Stage 1 (compile instrumented PGO library + control library):
#     LLVM_BIN=/path/to/llvm23/bin GUILLOTINE_SOURCE=/path/to/guillotine \
#       ./build-linux-pgo-bolt.sh compile <work_dir>
#
#   Stage 2 (build PGO + BOLT-instrumented library from prior-only profraw files):
#     LLVM_BIN=/path/to/llvm23/bin ./build-linux-pgo-bolt.sh pgo-bolt-prep <work_dir> <profraw_dir>
#
#   Stage 3 (apply BOLT from prior-only fdata files -> <work_dir>/final/lib/libguillotine_stateful.so):
#     LLVM_BIN=/path/to/llvm23/bin ./build-linux-pgo-bolt.sh bolt-apply <work_dir> <fdata_dir>
#
# IMPORTANT: PGO and BOLT profiles MUST be collected strictly on prior blocks
# 26,607,930..26,608,029, completely disjoint from scored blocks 26,608,030..26,609,029.
set -euo pipefail

GUILLOTINE_COMMIT="d2462d8c634f966bce325cf2b49dcff12a3a80f7"
here="$(cd "$(dirname "$0")" && pwd)"

stage="${1:?stage: compile | pgo-bolt-prep | bolt-apply}"
work="${2:?work directory}"
mkdir -p "$work"
work="$(cd "$work" && pwd)"

test "$(uname -sm)" = "Linux x86_64" || { echo "Requires Linux x86_64" >&2; exit 2; }
test "$(zig version)" = "0.17.1" || { echo "Requires Zig 0.17.1" >&2; exit 2; }
: "${LLVM_BIN:?path to LLVM 23 bin directory (clang, llvm-dis, llvm-profdata, llvm-bolt, merge-fdata, llvm-readelf)}"
for tool in clang llvm-dis llvm-profdata llvm-bolt merge-fdata llvm-readelf; do
    test -x "$LLVM_BIN/$tool" || { echo "Missing $LLVM_BIN/$tool" >&2; exit 1; }
done
"$LLVM_BIN/clang" --version | grep -F 'clang version 23.' >/dev/null || { echo "Expected LLVM/clang 23" >&2; exit 1; }
"$LLVM_BIN/llvm-bolt" --version | grep -E 'LLVM version 23\.' >/dev/null || { echo "Expected llvm-bolt 23" >&2; exit 1; }

rt="$("$LLVM_BIN/clang" --print-file-name=libclang_rt.profile-x86_64.a)"
if [ ! -s "$rt" ]; then
    rt="$("$LLVM_BIN/clang" --print-runtime-dir)/libclang_rt.profile.a"
fi
test -s "$rt" || { echo "Cannot locate libclang_rt.profile archive" >&2; exit 1; }

jobs="${BUILD_JOBS:-2}"
export STATEFUL_BUILD_DIR="$work/stage"
src_tree="$STATEFUL_BUILD_DIR/guillotine-${GUILLOTINE_COMMIT}"
cflags=(-O3 -c -fPIC -ffunction-sections -Wno-override-module)

case "$stage" in
    compile)
        # 1. Build control DSO with relocations enabled and capture exact zig build-lib invocation.
        STATEFUL_RELOCS=1 BUILD_JOBS="$jobs" "$here/build-native.sh" --out "$work/control"
        (
            cd "$src_tree"
            zig build stateful -Dllvm-jit=false -Doptimize=ReleaseFast -Dstrip=false \
                -Dstateful-relocs=true "-j${jobs}" --prefix "$work/control" --verbose \
                > "$work/control-build.log" 2>&1
        )
        # 2. Emit LLVM bitcode for the direct stateful module.
        python3 - "$work" "$src_tree" <<'PY'
import pathlib, shlex, shutil, subprocess, sys
work = pathlib.Path(sys.argv[1])
src_tree = pathlib.Path(sys.argv[2])
lines = (work / "control-build.log").read_text().splitlines()
cmds = [
    shlex.split(l.removeprefix("info(verbose): "))
    for l in lines
    if " build-lib " in l and " --name guillotine_stateful " in l
]
if len(cmds) != 1:
    raise RuntimeError(f"Expected 1 stateful build-lib command, found {len(cmds)}")
cmd = [arg for arg in cmds[0] if arg != "--listen=-"]
cmd += ["-fno-emit-bin", f"--verbose-llvm-bc={work / 'direct.bc'}"]
(work / "bitcode-command.txt").write_text(shlex.join(cmd))
subprocess.run(cmd, cwd=src_tree, check=True)
PY
        "$LLVM_BIN/llvm-dis" "$work/direct.bc" -o - | awk '
            /@nm_execute_osaka_v4/ { v4=1 }
            /@nm_execute_osaka_v3/ { v3=1 }
            /call .*@llvm\.lifetime\./ { bad=1 }
            END { exit (!v4 || !v3 || bad) }
        '
        # 3. Compile PGO-instrumented object and link PGO training DSO.
        "$LLVM_BIN/clang" "${cflags[@]}" -fprofile-generate -mllvm -vp-counters-per-site=16 \
            "$work/direct.bc" -o "$work/gen.o"
        STATEFUL_OBJECT="$work/gen.o" STATEFUL_RUNTIME="$rt" BUILD_JOBS="$jobs" \
            "$here/build-native.sh" --out "$work/pgo-train"
        # Drain readelf before matching. With pipefail an early grep exit can kill it with SIGPIPE.
        sections=$("$LLVM_BIN/llvm-readelf" -SW "$work/pgo-train/lib/libguillotine_stateful.so")
        grep -qF '__llvm_prf_cnts' <<<"$sections"
        echo "Stage 1 complete:"
        echo "  Control DSO:    $work/control/lib/libguillotine_stateful.so"
        echo "  PGO-train DSO:  $work/pgo-train/lib/libguillotine_stateful.so"
        echo "Next: collect LLVM_PROFILE_FILE=<profraw_dir>/engine-%p.profraw on prior blocks 26607930..26607979 ONLY."
        ;;

    pgo-bolt-prep)
        profraw_dir="${3:?directory containing prior-only engine-*.profraw files}"
        "$LLVM_BIN/llvm-profdata" merge -o "$work/direct.profdata" "$profraw_dir"/engine-*.profraw
        "$LLVM_BIN/llvm-profdata" show --all-functions --counts "$work/direct.profdata" > "$work/counters.txt"
        grep -qF 'nm_execute_osaka_v4' "$work/counters.txt"
        "$LLVM_BIN/clang" "${cflags[@]}" -Werror=profile-instr-out-of-date \
            -fprofile-use="$work/direct.profdata" "$work/direct.bc" -o "$work/use.o"
        STATEFUL_OBJECT="$work/use.o" STATEFUL_RELOCS=1 BUILD_JOBS="$jobs" \
            "$here/build-native.sh" --out "$work/pgo"
        cp "$work/pgo/lib/libguillotine_stateful.so" "$work/input.so"
        # Profiles left by an earlier run describe the previous input.so.
        rm -f "$work"/profile.*.fdata
        if [ -f "$src_tree/scripts/bolt-sanitize-symbols.py" ]; then
            python3 "$src_tree/scripts/bolt-sanitize-symbols.py" "$work/input.so"
        fi
        mkdir -p "$work/bolt-train/lib"
        "$LLVM_BIN/llvm-bolt" "$work/input.so" --use-gnu-stack=false -instrument \
            -o "$work/bolt-train/lib/libguillotine_stateful.so" \
            --instrumentation-file="$work/profile" -instrumentation-file-append-pid \
            > "$work/bolt-instrument.log" 2>&1
        python3 -B "$here/tests/native/verify_stack.py" \
            "$work/input.so" "$work/bolt-train/lib/libguillotine_stateful.so"
        echo "Stage 2 complete:"
        echo "  PGO DSO:        $work/pgo/lib/libguillotine_stateful.so"
        echo "  BOLT-train DSO: $work/bolt-train/lib/libguillotine_stateful.so"
        echo "Next: advance unprofiled prefix 26607930..26607979, then run BOLT-train DSO on prior blocks 26607980..26608029 ONLY."
        ;;

    bolt-apply)
        fdata_dir="${3:?directory containing prior-only profile.*.fdata files}"
        "$LLVM_BIN/merge-fdata" "$fdata_dir"/profile.*.fdata -o "$work/direct.fdata"
        test -s "$work/direct.fdata"
        mkdir -p "$work/final/lib"
        "$LLVM_BIN/llvm-bolt" "$work/input.so" -data="$work/direct.fdata" \
            -o "$work/final/lib/libguillotine_stateful.so" \
            -reorder-blocks=ext-tsp -reorder-functions=cdsort -split-functions -split-all-cold \
            -icf=1 --use-gnu-stack=false -dyno-stats > "$work/bolt-optimize.log" 2>&1
        python3 -B "$here/tests/native/verify_stack.py" "$work/final/lib/libguillotine_stateful.so"
        dynamic=$("$LLVM_BIN/llvm-readelf" -d "$work/final/lib/libguillotine_stateful.so")
        if grep -iq llvm <<<"$dynamic"; then
            echo "ERROR: final DSO links runtime LLVM!" >&2
            exit 1
        fi
        python3 - "$work/final/lib/libguillotine_stateful.so" <<'PY'
import ctypes, sys
lib = ctypes.CDLL(sys.argv[1])
if lib.nm_no_llvm_v1() != 1 or lib.nm_keccak_state() != 0:
    raise SystemExit("Invalid final engine state")
print("Verified final PGO+BOLT DSO:", sys.argv[1])
PY
        ;;

    *)
        echo "Unknown stage: $stage (expected compile | pgo-bolt-prep | bolt-apply)" >&2
        exit 2
        ;;
esac
