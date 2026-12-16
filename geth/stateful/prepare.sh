#!/usr/bin/env bash
# Export and patch a clean Geth v1.17.11 tree with the stateful Guillotine EVMC integration.
# Never modifies the input checkout in place.
set -euo pipefail

here="$(cd "$(dirname "$0")" && pwd)"
shared="$(cd "$here/../../go-stateful" && pwd)"
src="${1:?usage: prepare.sh <geth-repo-or-dir-or-tarball> <new-output-dir> [--with-tests]}"
out="${2:?provide a new output directory}"
with_tests=0
if [[ "${3:-}" == "--with-tests" ]]; then
    with_tests=1
fi

pin=8f1cb1550562e2066276b9b815af025758e03926

if [[ -e "$out" ]]; then
    echo "Output directory already exists: $out" >&2
    exit 2
fi
mkdir -p "$out"

if [[ -d "$src/.git" ]] || git -C "$src" rev-parse --git-dir >/dev/null 2>&1; then
    git -C "$src" cat-file -e "$pin^{commit}"
    git -C "$src" archive "$pin" | tar -x -C "$out"
elif [[ -f "$src" ]]; then
    tar -xzf "$src" --strip-components=1 -C "$out"
elif [[ -d "$src" ]]; then
    cp -R "$src/." "$out/"
    rm -rf "$out/.git"
else
    echo "Unsupported Geth source: $src" >&2
    exit 2
fi

(
    cd "$out"
    test ! -e core/vm/stateful
    git apply --no-index --whitespace=error "$here/geth.patch"
    cp "$here/guillotine_host.go" core/state/guillotine_host.go
    cp "$here/stateful.go" core/vm/stateful.go
    mkdir -p core/vm/stateful
    for f in evmc_guillotine.h profile.h tier2.h writeback.h worker.h host.h host.c; do
        cp "$shared/$f" "core/vm/stateful/$f"
    done
    git apply --no-index --whitespace=error "$here/host.patch"
    cp "$here/host.go" core/vm/stateful/host.go
    cp "$here/stats.go" core/vm/stateful/stats.go
    cp "$here/receipt_linux.go" core/vm/stateful/receipt_linux.go
    if [[ "$with_tests" == "1" ]]; then
        cp "$here/tests/bridge_test.go" core/vm/stateful/bridge_test.go
        cp "$here/tests/isolation_test.go" core/vm/stateful/isolation_test.go
        cp "$here/tests/guillotine_host_test.go" core/vm/runtime/guillotine_host_test.go
        cp "$here/tests/deep_runtime_test.go" core/vm/runtime/deep_runtime_test.go
        cp "$here/tests/parity_test.go" core/vm/runtime/guillotine_parity_test.go
    fi
)

echo "Prepared stateful Geth v1.17.11 ($pin) at $out (tests=$with_tests)"
