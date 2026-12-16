#!/usr/bin/env bash
# Export and patch a clean Erigon v3.8.3 tree with the stateful Guillotine EVMC integration.
# Never modifies the input checkout in place.
set -euo pipefail

here="$(cd "$(dirname "$0")" && pwd)"
shared="$(cd "$here/../../go-stateful" && pwd)"
src="${1:?usage: prepare.sh <erigon-repo-or-dir-or-tarball> <new-output-dir> [--with-tests]}"
out="${2:?provide a new output directory}"
with_tests=0
if [[ "${3:-}" == "--with-tests" ]]; then
    with_tests=1
fi

pin=0c8ba465bd6377e548dc7ab573adb43c1d6f0cd0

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
    echo "Unsupported Erigon source: $src" >&2
    exit 2
fi

(
    cd "$out"
    test ! -e execution/vm/stateful
    git apply --no-index --whitespace=error "$here/erigon.patch"
    cp "$here/guillotine_wb.go" execution/state/guillotine_wb.go
    cp "$here/stateful.go" execution/vm/stateful.go
    mkdir -p execution/vm/stateful
    for f in evmc_guillotine.h profile.h tier2.h writeback.h worker.h host.h host.c; do
        cp "$shared/$f" "execution/vm/stateful/$f"
    done
    git apply --no-index --whitespace=error "$here/root.patch"
    cp "$here/host.go" execution/vm/stateful/host.go
    cp "$here/receipt_linux.go" execution/vm/stateful/receipt_linux.go
    if [[ "$with_tests" == "1" ]]; then
        cp "$here/tests/undo_test.go" execution/state/guillotine_undo_test.go
        cp "$here/tests/bridge_test.go" execution/vm/stateful/bridge_test.go
        cp "$here/tests/occ_test.go" execution/vm/stateful/occ_test.go
        cp "$here/tests/lifecycle_test.go" execution/vm/stateful/lifecycle_test.go
        cp "$here/tests/guillotine_host_test.go" execution/vm/runtime/guillotine_host_test.go
        cp "$here/tests/deep_runtime_test.go" execution/vm/runtime/deep_runtime_test.go
        cp "$here/tests/guillotine_largecode_test.go" execution/vm/runtime/
        cp "$here/tests/guillotine_root_test.go" execution/vm/runtime/
        cp "$here/tests/parity_test.go" execution/vm/runtime/guillotine_parity_test.go
    fi
)

echo "Prepared stateful Erigon v3.8.3 ($pin) at $out (tests=$with_tests)"
