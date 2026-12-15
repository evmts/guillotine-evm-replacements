#!/usr/bin/env bash
set -euo pipefail

: "${GUILLOTINE_EVMC_LIB:?absolute path to the Guillotine EVMC library}"
output="${1:?path to the native adapter}"
here="$(dirname "$(realpath "$0")")"
library="$(realpath "$GUILLOTINE_EVMC_LIB")"
case "${NETHERMIND_FRAME_MODE:-interpreter}" in
    interpreter)
        : "${GUILLOTINE_SOURCE:?path to the pinned Guillotine checkout}"
        opts=(-I "$GUILLOTINE_SOURCE/sdks/c/include")
        ;;
    hosted) opts=(-DPURE_HOSTED -I "$here/../c-stateful") ;;
    *) echo 'Expected NETHERMIND_FRAME_MODE=interpreter or hosted' >&2; exit 2 ;;
esac
link=(-shared -Wl,-z,defs)
if [[ $(uname) == Darwin ]]; then link=(-dynamiclib); fi
cc -std=c11 -O3 -Wall -Wextra -Werror -fPIC "${opts[@]}" "$here/pure_evm.c" "$library" \
    "${link[@]}" -Wl,-rpath,"$(dirname "$library")" -o "$output"
