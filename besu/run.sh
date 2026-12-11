#!/usr/bin/env bash
set -euo pipefail

here="$(dirname "$(realpath "$0")")"
cd "$here"
build="$(realpath -m "${BENCH_BUILD_DIR:-.build}")"
version=26.11.3
archive="besu-$version.tar.gz"
sha256=b72566db39eff87362e850bc7e51192acbfccd4b82d25134e732c02d475977ed
besu="${BESU_HOME:-$build/besu-$version}"
mkdir -p "$build/classes"

if [ ! -d "$besu/lib" ]; then
    scratch="$(mktemp -d "$build/.extract.XXXXXX")"
    trap 'rm -rf "$scratch"' EXIT
    curl -fLsS -o "$scratch/$archive" "https://github.com/besu-eth/besu/releases/download/$version/$archive"
    printf '%s  %s\n' "$sha256" "$scratch/$archive" | sha256sum -c -
    mkdir -p "$besu"
    tar xzf "$scratch/$archive" -C "$besu" --strip-components=1
fi

"$here/../nethermind/build-native.sh" "$build/libpure_evm.so"
javac -cp "$besu/lib/*" -d "$build/classes" "$here/Bench.java" "$here/GuillotineEvm.java"
java --enable-native-access=ALL-UNNAMED -XX:ActiveProcessorCount=1 \
    -cp "$build/classes:$besu/lib/*" Bench "$build/libpure_evm.so" "$@"
