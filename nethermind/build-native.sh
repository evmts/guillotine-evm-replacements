#!/usr/bin/env bash
set -euo pipefail

: "${GUILLOTINE_SOURCE:?path to the pinned Guillotine checkout}"
: "${GUILLOTINE_EVMC_LIB:?absolute path to libguillotine_evmc.so}"
output="${1:?path to output libpure_evm.so}"
here="$(dirname "$(realpath "$0")")"
library="$(realpath "$GUILLOTINE_EVMC_LIB")"

cc -std=c11 -O3 -Wall -Wextra -Werror -fPIC -shared \
    -I "$GUILLOTINE_SOURCE/sdks/c/include" "$here/pure_evm.c" "$library" \
    -Wl,-rpath,"$(dirname "$library")" -Wl,-z,defs -o "$output"
