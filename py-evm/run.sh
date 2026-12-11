#!/usr/bin/env bash
set -euo pipefail

: "${GUILLOTINE_SOURCE:?path to the pinned Guillotine checkout}"
: "${GUILLOTINE_EVMC_LIB:?absolute path to libguillotine_evmc.so}"
here="$(dirname "$(realpath "$0")")"
build="${BENCH_BUILD_DIR:-$here/.build}"
library="$(realpath "$GUILLOTINE_EVMC_LIB")"
mkdir -p "$build"
cc -std=c11 -O3 -Wall -Wextra -Werror -fPIC -shared \
    -I "$GUILLOTINE_SOURCE/sdks/c/include" "$here/prague_evmc.c" "$library" \
    -Wl,-rpath,"$(dirname "$library")" -Wl,-z,defs -o "$build/libprague_evmc.so"
"${PYTHON:-python3}" "$here/benchmark.py" "$build/libprague_evmc.so" "$library" "$@"
