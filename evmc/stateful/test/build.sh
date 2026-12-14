#!/usr/bin/env bash
set -euo pipefail
here="$(cd "$(dirname "$0")" && pwd)"
evmc=${1:?provide an EVMC v12.1.0 source tree}
out=${2:?provide an output directory}
mkdir -p "$out"
"${CC:-cc}" -O2 -I"$evmc/include" -c "$evmc/lib/loader/loader.c" -o "$out/loader.o"
for test in storage accounts calls; do
    "${CXX:-c++}" -std=c++17 -O3 -I"$evmc/include" "$here/$test.cpp" "$out/loader.o" -pthread -ldl -o "$out/$test"
done
