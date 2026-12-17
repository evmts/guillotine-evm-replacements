#!/usr/bin/env bash
set -euo pipefail
dir=$(cd "$(dirname "$0")" && pwd)
tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT
export GUILLOTINE_EVMC="${1:?witness VM library required}" GUILLOTINE_EVMC_LIB="$1"
unset GUILLOTINE_WITNESS_HASH_LIB
"${CC:-cc}" -std=c11 -O2 -Wall -Wextra -Werror -pthread "$dir/test_witness.c" "$dir/witness_code.c" -ldl -o "$tmp/test"
GUILLOTINE_WITNESS_CODE=off "$tmp/test" 0
GUILLOTINE_WITNESS_CODE=share "$tmp/test" 1
GUILLOTINE_WITNESS_CODE=verify "$tmp/test" 2
GUILLOTINE_WITNESS_CODE=hash "$tmp/test" 3
GUILLOTINE_WITNESS_CODE=invalid "$tmp/test" -1
GUILLOTINE_WITNESS_CODE=share GUILLOTINE_EVMC_LIB=other "$tmp/test" -1
GUILLOTINE_WITNESS_CODE=hash GUILLOTINE_WITNESS_HASH_LIB="${2:?standalone hash library required}" "$tmp/test" 3
GUILLOTINE_WITNESS_CODE=share GUILLOTINE_EVMC_LIB="$2" GUILLOTINE_EVMC="$2" "$tmp/test" -1
"${CC:-cc}" -std=c11 -O2 -Wall -Wextra -Werror -pthread "$dir/test_owned.c" "$dir/witness_code.c" -ldl -o "$tmp/owned"
GUILLOTINE_WITNESS_CODE=retain "$tmp/owned"
GUILLOTINE_WITNESS_CODE=audit "$tmp/owned"
