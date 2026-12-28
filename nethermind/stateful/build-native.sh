#!/usr/bin/env bash
# Reproducibly build libguillotine_stateful.{so,dylib} against pinned canonical
# evmts/guillotine commit d2462d8c634f966bce325cf2b49dcff12a3a80f7.
set -euo pipefail

GUILLOTINE_COMMIT="d2462d8c634f966bce325cf2b49dcff12a3a80f7"
GUILLOTINE_URL="https://github.com/evmts/guillotine.git"
GUILLOTINE_TARBALL="https://codeload.github.com/evmts/guillotine/tar.gz/${GUILLOTINE_COMMIT}"

here="$(cd "$(dirname "$0")" && pwd)"
build="${STATEFUL_BUILD_DIR:-$here/.build}"
mkdir -p "$build"
build="$(cd "$build" && pwd)"

run_tests=0
out="$build/native"
while [ "$#" -gt 0 ]; do
    case "$1" in
        --test) run_tests=1; shift ;;
        --out) out="$2"; shift 2 ;;
        *) echo "Usage: $0 [--test] [--out <dir>]" >&2; exit 2 ;;
    esac
done

mkdir -p "$out"
out="$(cd "$out" && pwd)"

jobs="${BUILD_JOBS:-2}"
export CARGO_BUILD_JOBS="${CARGO_BUILD_JOBS:-$jobs}"

if ! command -v zig >/dev/null 2>&1; then
    echo "zig 0.17.1 is required in PATH" >&2
    exit 1
fi
if [ "$(zig version)" != "0.17.1" ]; then
    echo "Expected zig 0.17.1, found $(zig version)" >&2
    exit 1
fi

work="$build/guillotine-${GUILLOTINE_COMMIT}"
stamp="$work/.stateful-patched"

# The stamp is a copy of the applied patch, so a changed patch gets a fresh tree.
if ! cmp -s "$here/native/guillotine-stateful.patch" "$stamp"; then
    rm -rf "$work"
    mkdir -p "$work"
    # .git is a file in worktrees and submodules.
    if [ -n "${GUILLOTINE_SOURCE:-}" ] && [ -e "$GUILLOTINE_SOURCE/.git" ]; then
        if ! git -C "$GUILLOTINE_SOURCE" cat-file -e "${GUILLOTINE_COMMIT}^{commit}" 2>/dev/null; then
            echo "GUILLOTINE_SOURCE does not contain commit ${GUILLOTINE_COMMIT}" >&2
            exit 1
        fi
        git -C "$GUILLOTINE_SOURCE" archive "$GUILLOTINE_COMMIT" | tar -x -C "$work"
    elif [ -n "${GUILLOTINE_SOURCE:-}" ] && [ -f "$GUILLOTINE_SOURCE/build.zig" ]; then
        (cd "$GUILLOTINE_SOURCE" && tar --exclude=.git --exclude=.jj --exclude=.zig-cache --exclude=zig-out --exclude=target -cf - .) | tar -x -C "$work"
    else
        echo "Fetching pinned evmts/guillotine ${GUILLOTINE_COMMIT} from GitHub..."
        curl -fLsS "$GUILLOTINE_TARBALL" | tar -xz --strip-components=1 -C "$work"
    fi

    cp "$here/native/stateful.zig" "$work/src/stateful.zig"
    cp "$here/native/nethermind_host_db.zig" "$work/src/nethermind_host_db.zig"
    (cd "$work" && patch -p1 --batch --forward < "$here/native/guillotine-stateful.patch")
    cp "$here/native/guillotine-stateful.patch" "$stamp"
else
    # Keep adapter Zig files synced if edited during iterative development
    cp "$here/native/stateful.zig" "$work/src/stateful.zig"
    cp "$here/native/nethermind_host_db.zig" "$work/src/nethermind_host_db.zig"
fi

extra_zig_args=()
if [ -n "${STATEFUL_OBJECT:-}" ]; then
    extra_zig_args+=("-Dstateful-object=${STATEFUL_OBJECT}")
fi
if [ -n "${STATEFUL_RUNTIME:-}" ]; then
    extra_zig_args+=("-Dstateful-runtime=${STATEFUL_RUNTIME}")
fi
if [ "${STATEFUL_RELOCS:-0}" = "1" ]; then
    extra_zig_args+=("-Dstateful-relocs=true")
fi
strip_flag="${STATEFUL_STRIP:-false}"

(
    cd "$work"
    zig build stateful \
        -Dllvm-jit=false \
        -Doptimize=ReleaseFast \
        "-Dstrip=${strip_flag}" \
        "-j${jobs}" \
        --prefix "$out" \
        ${extra_zig_args[@]+"${extra_zig_args[@]}"}

    if [ "$run_tests" -eq 1 ]; then
        zig build test-stateful -Dllvm-jit=false -Doptimize=ReleaseFast "-j${jobs}"
    fi
)

case "$(uname -s)" in
    Darwin) lib="$out/lib/libguillotine_stateful.dylib" ;;
    Linux)  lib="$out/lib/libguillotine_stateful.so" ;;
    *) echo "Unsupported OS: $(uname -s)" >&2; exit 2 ;;
esac

test -s "$lib"
python3 - "$lib" <<'PY'
import ctypes, os, sys
if "GUILLOTINE_NO_KECCAK_CACHE" in os.environ:
    raise SystemExit("GUILLOTINE_NO_KECCAK_CACHE must not be set")
lib = ctypes.CDLL(sys.argv[1])
if lib.nm_no_llvm_v1() != 1:
    raise SystemExit("Expected nm_no_llvm_v1() == 1")
if lib.nm_keccak_state() != 0:
    raise SystemExit("Expected initial nm_keccak_state() == 0")
for sym in ("nm_new", "nm_free", "nm_execute_osaka_v3", "nm_execute_osaka_v4", "nm_stats_v1"):
    getattr(lib, sym)
print(f"Verified {sys.argv[1]} (no-LLVM=1, keccak=0, v3+v4 symbols present)")
PY
