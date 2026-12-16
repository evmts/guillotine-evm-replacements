#!/usr/bin/env bash
set -euo pipefail

if [[ ${1:-} == --hosted-pairs ]]; then
    [[ $# == 2 ]] || { echo 'Expected --hosted-pairs NEW_DIRECTORY' >&2; exit 2; }
    export NETHERMIND_FRAME_MODE=hosted
    output="$2"
    if [[ $output != /* ]]; then output="$PWD/$output"; fi
    [[ ! -e $output ]] || { echo "Already exists: $output" >&2; exit 2; }
fi

here="$(dirname "$(realpath "$0")")"
mkdir -p "${BENCH_BUILD_DIR:-$here/.build}"
build="$(realpath "${BENCH_BUILD_DIR:-$here/.build}")"
mkdir -p "$build/native"
# Reuse the standalone setup's pinned archive and dependency preparation.
export BENCH_BUILD_DIR="$build"
export NethermindSource="${NethermindSource:-$build/source/nethermind-8b187c8ce01590ea60cfae0aa6cc0665bb70c74e}"
"$here/../run.sh" --prepare > "$build/setup.log" 2>&1 || { cat "$build/setup.log"; exit 1; }
export LD_LIBRARY_PATH="$build/native${LD_LIBRARY_PATH:+:$LD_LIBRARY_PATH}"
if [[ $(uname) == Darwin ]]; then
    export DYLD_LIBRARY_PATH="$build/native${DYLD_LIBRARY_PATH:+:$DYLD_LIBRARY_PATH}"
fi
export DOTNET_TieredPGO=1 DOTNET_CLI_TELEMETRY_OPTOUT=1
export OfficialSource="$build/OpcodeChainBenchmarks.cs"
python3 "$here/inject.py" \
    "$NethermindSource/src/Nethermind/Nethermind.Evm.Benchmark/OpcodeChainBenchmarks.cs" "$OfficialSource"

cd "$here"
project="$here/OfficialBench.csproj"
dotnet build "$project" -c Release -m:"${BUILD_JOBS:-4}"
if [[ ${1:-} == --hosted-pairs ]]; then
    exec python3 "$here/hosted_pairs.py" "$output"
fi
dotnet run --project "$project" -c Release --no-build -- --verify
if [ "${1:-}" != "--verify" ]; then
    for engine in Nethermind Guillotine; do
        dotnet run --project "$project" -c Release --no-build -- \
            --filter "*OpcodeChainBenchmarks*Engine: \"$engine\"*" --exporters json \
            --artifacts "$build/results/$engine" "$@"
    done
fi
