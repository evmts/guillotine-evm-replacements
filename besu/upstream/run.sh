#!/usr/bin/env bash
set -euo pipefail

: "${GUILLOTINE_SOURCE:?path to the pinned Guillotine checkout}"
: "${GUILLOTINE_EVMC_LIB:?absolute path to libguillotine_evmc.so}"
here="$(dirname "$(realpath "$0")")"
build="$(realpath -m "${BENCH_BUILD_DIR:-$here/.build}")"
release=26.11.3
source_pin=88978bb4849f97fc0413636d243bbbe0b90c47f1
source_url="https://raw.githubusercontent.com/besu-eth/besu/$source_pin"
besu="${BESU_HOME:-$build/besu-$release}"
fixture_dir="$build/evmtool/src/test/benchmarks"
launcher="$build/evmtool/build/install/evmtool/bin"
generated="$build/generated"
mkdir -p "$fixture_dir" "$launcher" "$generated" "$build/classes"

if [ ! -d "$besu/lib" ]; then
    archive="besu-$release.tar.gz"
    sha256=b72566db39eff87362e850bc7e51192acbfccd4b82d25134e732c02d475977ed
    scratch="$(mktemp -d "$build/.extract.XXXXXX")"
    trap 'rm -rf "$scratch"' EXIT
    curl -fLsS -o "$scratch/$archive" "https://github.com/besu-eth/besu/releases/download/$release/$archive"
    printf '%s  %s\n' "$sha256" "$scratch/$archive" | sha256sum -c -
    mkdir -p "$besu"
    tar xzf "$scratch/$archive" -C "$besu" --strip-components=1
fi

for name in bench-loop.sh evmtool-genesis.json; do
    curl -fLsS -o "$fixture_dir/$name" "$source_url/ethereum/evmtool/src/test/benchmarks/$name"
done
processor=evm/src/main/java/org/hyperledger/besu/evm/processor/AbstractMessageProcessor.java
curl -fLsS -o "$build/AbstractMessageProcessor.java" "$source_url/$processor"
python3 "$here/prepare.py" "$fixture_dir/bench-loop.sh" "$build/AbstractMessageProcessor.java" "$generated"
javac -cp "$besu/lib/*" -d "$build/classes" \
    "$here/GuillotineToolFrames.java" "$generated/AbstractMessageProcessor.java"

library="$(realpath "$GUILLOTINE_EVMC_LIB")"
cc -std=c11 -O3 -Wall -Wextra -Werror -fPIC -shared \
    -I "$GUILLOTINE_SOURCE/sdks/c/include" "$here/istanbul_evmc.c" "$library" \
    -Wl,-rpath,"$(dirname "$library")" -Wl,-z,defs -o "$build/libistanbul_evmc.so"

# The pinned script locates the installed evmtool at this relative path.
cp "$here/evm.sh" "$launcher/evm"
export BESU_OFFICIAL_BUILD="$build"
export BESU_OFFICIAL_HOME="$(realpath "$besu")"
python3 "$here/measure.py" "$fixture_dir" "$@"
