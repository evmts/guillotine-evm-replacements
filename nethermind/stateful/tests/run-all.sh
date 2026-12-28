#!/usr/bin/env bash
# Run the complete native + managed verification suite for Nethermind + Guillotine stateful v4.
set -euo pipefail

here="$(cd "$(dirname "$0")" && pwd)"
root="$(cd "$here/.." && pwd)"
build="${STATEFUL_BUILD_DIR:-$root/.build}"
mkdir -p "$build"
build="$(cd "$build" && pwd)"

jobs="${BUILD_JOBS:-2}"
export DOTNET_CLI_TELEMETRY_OPTOUT=1
export DOTNET_PROCESSOR_COUNT="${DOTNET_PROCESSOR_COUNT:-$jobs}"
export MSBUILDDISABLENODEREUSE=1
export DOTNET_CLI_USE_MSBUILD_SERVER=0
export DOTNET_NOLOGO=1

case "$(uname -s)" in
    Darwin) libname="libguillotine_stateful.dylib" ;;
    Linux)  libname="libguillotine_stateful.so" ;;
    *) echo "Unsupported OS: $(uname -s)" >&2; exit 2 ;;
esac

# 1. Native build + Zig unit tests (unless SKIP_NATIVE=1)
native_dir="$build/native"
if [ "${SKIP_NATIVE:-0}" != "1" ]; then
    BUILD_JOBS="$jobs" STATEFUL_BUILD_DIR="$build" "$root/build-native.sh" --test --out "$native_dir"
fi
lib="$native_dir/lib/$libname"
test -s "$lib"

# 2. Native ABI, adversarial (13 suites), lifecycle/concurrency, and build/verifier gate tests
echo "=== [Native 1/4] ABI v3+v4 & Keccak TLS ==="
python3 -B "$here/native/abi.py" "$lib"

echo "=== [Native 2/4] Adversarial v3+v4 (13 suites) ==="
adv_args=("$lib")
if [ -n "${BASELINE_LIB:-}" ]; then
    adv_args+=("--baseline" "$BASELINE_LIB")
fi
python3 -B "$here/native/test_adversarial.py" "${adv_args[@]}"

echo "=== [Native 3/4] Lifecycle, Thread Migration & Ownership ==="
python3 -B "$here/native/test_lifecycle.py" "$lib"

echo "=== [Native 4/4] ELF Stack, PGO Gate & Optimized-Mode Unit Tests ==="
python3 -B "$here/native/test_verify_stack.py"
python3 -B "$here/native/test_pgo_checks.py"
python3 -B "$here/native/test_optimized_mode.py"

# 3. Managed Nethermind integration build & tests
nm_work="$build/nethermind-8b187c8ce01590ea60cfae0aa6cc0665bb70c74e"
if [ "${SKIP_MANAGED_BUILD:-0}" != "1" ]; then
    PUBLISH_NODE=0 SKIP_NATIVE=1 BUILD_JOBS="$jobs" STATEFUL_BUILD_DIR="$build" "$root/build-node.sh"
fi

dotnet_extra=()
if [ "${NETHERMIND_OFFLINE:-0}" = "1" ]; then
    if [ -f "$nm_work/nuget.config" ]; then
        dotnet_extra+=("-p:RestoreConfigFile=$nm_work/nuget.config")
    fi
    dotnet_extra+=("-p:NuGetAudit=false" "-p:RestoreIgnoreFailedSources=true")
fi

managed_proj="$here/managed/ManagedParity.csproj"
managed_out="$build/managed-test-out"
rm -rf "$managed_out"
mkdir -p "$managed_out"

echo "=== [Managed] Building ManagedParity harness ==="
dotnet build "$managed_proj" -c Release "-m:${jobs}" \
    "-p:NethermindSource=$nm_work" \
    ${dotnet_extra[@]+"${dotnet_extra[@]}"}

export DYLD_LIBRARY_PATH="$native_dir/lib${DYLD_LIBRARY_PATH:+:$DYLD_LIBRARY_PATH}"
export LD_LIBRARY_PATH="$native_dir/lib${LD_LIBRARY_PATH:+:$LD_LIBRARY_PATH}"
dll="$here/managed/bin/Release/net11.0/ManagedParity.dll"

echo "=== [Managed 1/4] Stock vs Guillotine Osaka/BPO2 Parity ==="
NM_MAINNET_ARM=stock NM_FULL=0 dotnet "$dll" --parity > "$managed_out/stock.jsonl"
NM_MAINNET_ARM=guillotine NM_FULL=1 NM_TEST_COVERAGE="$managed_out/events.jsonl" \
    dotnet "$dll" --parity > "$managed_out/guillotine.jsonl"
python3 -B "$here/managed/verify_parity.py" "$managed_out"

echo "=== [Managed 2/4] Real FootprintRecorder Non-Opaque Verification ==="
NM_MAINNET_ARM=guillotine NM_FULL=1 dotnet "$dll" --footprint

echo "=== [Managed 3/4] Cooperative Mid-Execution Cancellation & Worker Reuse ==="
NM_MAINNET_ARM=guillotine NM_FULL=1 dotnet "$dll" --cancel

echo "=== [Managed 4/4] Multi-Threaded Concurrency & Lock-Free Pool Isolation ==="
NM_MAINNET_ARM=guillotine NM_FULL=1 dotnet "$dll" --concurrency

echo "ALL NATIVE + MANAGED STATEFUL VERIFICATION SUITES PASSED!"
