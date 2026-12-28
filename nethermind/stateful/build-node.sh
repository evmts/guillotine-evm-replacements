#!/usr/bin/env bash
# Reproducibly build Nethermind 2.3.0 (8b187c8c) with the stateful Guillotine v4 bridge.
#
# Environment variables:
#   GUILLOTINE_SOURCE   Optional local git checkout of evmts/guillotine@d2462d8c...
#   NETHERMIND_SOURCE   Optional local unmodified Nethermind@8b187c8c... source directory
#   STATEFUL_BUILD_DIR  Build workspace root (default: nethermind/stateful/.build)
#   BUILD_JOBS          Max parallel build jobs (default: 2)
#   NETHERMIND_OFFLINE  Set to 1 to build strictly offline against NUGET_PACKAGES
#   SKIP_NATIVE         Set to 1 if libguillotine_stateful is already built
#   PUBLISH_NODE        Set to 1 to publish full Nethermind.Runner (default: 1)
set -euo pipefail

NETHERMIND_COMMIT="8b187c8ce01590ea60cfae0aa6cc0665bb70c74e"
NETHERMIND_TARBALL="https://codeload.github.com/NethermindEth/nethermind/tar.gz/${NETHERMIND_COMMIT}"

here="$(cd "$(dirname "$0")" && pwd)"
build="${STATEFUL_BUILD_DIR:-$here/.build}"
mkdir -p "$build"
build="$(cd "$build" && pwd)"

jobs="${BUILD_JOBS:-2}"
export DOTNET_CLI_TELEMETRY_OPTOUT=1
export DOTNET_PROCESSOR_COUNT="${DOTNET_PROCESSOR_COUNT:-$jobs}"
export MSBUILDDISABLENODEREUSE=1
export DOTNET_CLI_USE_MSBUILD_SERVER=0
export DOTNET_NOLOGO=1

case "$(uname -s)-$(uname -m)" in
    Linux-x86_64)  rid="linux-x64";  libname="libguillotine_stateful.so" ;;
    Darwin-arm64)  rid="osx-arm64";  libname="libguillotine_stateful.dylib" ;;
    *) echo "Unsupported platform: $(uname -s)-$(uname -m)" >&2; exit 2 ;;
esac

if ! command -v dotnet >/dev/null 2>&1; then
    echo "dotnet 11.0.101 SDK is required in PATH" >&2
    exit 1
fi

# 1. Build native libguillotine_stateful unless SKIP_NATIVE=1
native_dir="$build/native"
if [ "${SKIP_NATIVE:-0}" != "1" ]; then
    "$here/build-native.sh" --out "$native_dir"
fi
test -s "$native_dir/lib/$libname"

# 2. Prepare disposable patched Nethermind source tree (never mutates NETHERMIND_SOURCE)
nm_work="$build/nethermind-${NETHERMIND_COMMIT}"
nm_stamp="$nm_work/.stateful-injected"
# The stamp is a copy of the injector, so changed edits get a fresh tree.
if ! cmp -s "$here/managed/inject.py" "$nm_stamp"; then
    rm -rf "$nm_work"
    mkdir -p "$nm_work"
    if [ -n "${NETHERMIND_SOURCE:-}" ] && [ -e "$NETHERMIND_SOURCE/.git" ]; then
        if ! git -C "$NETHERMIND_SOURCE" cat-file -e "${NETHERMIND_COMMIT}^{commit}" 2>/dev/null; then
            echo "NETHERMIND_SOURCE does not contain commit ${NETHERMIND_COMMIT}" >&2
            exit 1
        fi
        git -C "$NETHERMIND_SOURCE" archive "$NETHERMIND_COMMIT" | tar -x -C "$nm_work"
    elif [ -n "${NETHERMIND_SOURCE:-}" ] && [ -d "$NETHERMIND_SOURCE/src/Nethermind" ]; then
        (cd "$NETHERMIND_SOURCE" && tar --exclude=.git --exclude=artifacts --exclude=bin --exclude=obj -cf - .) | tar -x -C "$nm_work"
    else
        echo "Fetching pinned Nethermind ${NETHERMIND_COMMIT} from GitHub..."
        curl -fLsS "$NETHERMIND_TARBALL" | tar -xz --strip-components=1 -C "$nm_work"
    fi
fi

inject_args=()
if [ "${NETHERMIND_OFFLINE:-0}" != "1" ]; then
    inject_args+=("--pin-crypto")
fi
python3 "$here/managed/inject.py" "$nm_work" ${inject_args[@]+"${inject_args[@]}"}
cp "$here/managed/inject.py" "$nm_stamp"

# 3. Build or publish Nethermind
dotnet_extra=()
if [ "${NETHERMIND_OFFLINE:-0}" = "1" ]; then
    if [ -n "${NUGET_PACKAGES:-}" ]; then
        cat > "$nm_work/nuget.config" <<EOF
<?xml version="1.0" encoding="utf-8"?>
<configuration>
  <packageSources>
    <clear />
    <add key="local-cache" value="$NUGET_PACKAGES" />
  </packageSources>
</configuration>
EOF
        dotnet_extra+=("-p:RestoreConfigFile=$nm_work/nuget.config")
    fi
    dotnet_extra+=("-p:NuGetAudit=false" "-p:RestoreIgnoreFailedSources=true")
fi

if [ "${PUBLISH_NODE:-1}" = "1" ]; then
    node_out="${NODE_OUT_DIR:-$build/node}"
    mkdir -p "$node_out"
    dotnet publish "$nm_work/src/Nethermind/Nethermind.Runner/Nethermind.Runner.csproj" \
        -c Release \
        -r "$rid" \
        --self-contained false \
        "-m:${jobs}" \
        -o "$node_out" \
        ${dotnet_extra[@]+"${dotnet_extra[@]}"}
    cp "$native_dir/lib/$libname" "$node_out/$libname"
    echo "Published Nethermind node + $libname to $node_out"
else
    dotnet build "$nm_work/src/Nethermind/Nethermind.Consensus/Nethermind.Consensus.csproj" \
        -c Release \
        "-m:${jobs}" \
        ${dotnet_extra[@]+"${dotnet_extra[@]}"}
    echo "Built Nethermind.Evm + Nethermind.Consensus in $nm_work"
fi
