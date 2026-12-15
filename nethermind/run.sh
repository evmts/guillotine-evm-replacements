#!/usr/bin/env bash
set -euo pipefail

here="$(dirname "$(realpath "$0")")"
cd "$here"
mkdir -p "${BENCH_BUILD_DIR:-.build}"
build="$(realpath "${BENCH_BUILD_DIR:-.build}")"
source_revision=8b187c8ce01590ea60cfae0aa6cc0665bb70c74e
export NethermindSource="${NethermindSource:-$build/source/nethermind-$source_revision}"
export DOTNET_CLI_TELEMETRY_OPTOUT=1
export DOTNET_TieredPGO=1
export LD_LIBRARY_PATH="$build/native${LD_LIBRARY_PATH:+:$LD_LIBRARY_PATH}"
mkdir -p "$build/native" "$build/source"

if [ ! -d "$NethermindSource" ]; then
    scratch="$(mktemp -d "$build/source/.extract.XXXXXX")"
    trap 'rm -rf "$scratch"' EXIT
    curl -fLsS "https://codeload.github.com/NethermindEth/nethermind/tar.gz/$source_revision" |
        tar xz -C "$scratch"
    # Pin the fixed transitive package in the extracted copy. Both engines
    # build from this same release source and use the same dependency graph.
    python3 - "$scratch/nethermind-$source_revision/Directory.Packages.props" <<'PY'
from pathlib import Path
import sys

props = Path(sys.argv[1])
original = props.read_text()
addition = """
  <PropertyGroup>
    <CentralPackageTransitivePinningEnabled>true</CentralPackageTransitivePinningEnabled>
  </PropertyGroup>
  <ItemGroup>
    <PackageVersion Include="Microsoft.Bcl.Cryptography" Version="10.0.16" />
  </ItemGroup>"""
if original.count("<Project>") != 1:
    raise SystemExit("Unexpected Nethermind central package file")
props.write_text(original.replace("<Project>", "<Project>" + addition, 1))
PY
    mv "$scratch/nethermind-$source_revision" "$NethermindSource"
fi

suffix=so
if [[ $(uname) == Darwin ]]; then
    suffix=dylib
    export DYLD_LIBRARY_PATH="$build/native${DYLD_LIBRARY_PATH:+:$DYLD_LIBRARY_PATH}"
fi
"$here/build-native.sh" "$build/native/libpure_evm.$suffix"
if [ "${1:-}" = "--prepare" ]; then
    exit 0
fi
project="$here/NethermindBench.csproj"
dotnet build "$project" -c Release -m:"${BUILD_JOBS:-4}"
dotnet run --project "$project" -c Release --no-build -- --verify
if [ "${1:-}" != "--verify" ]; then
    dotnet run --project "$project" -c Release --no-build -- --filter '*EvmBenchmarks*' --exporters json "$@"
fi
