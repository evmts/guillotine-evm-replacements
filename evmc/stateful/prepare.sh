#!/usr/bin/env bash
# Export a pristine benchmark tree. Never patch the user's checkout in place.
set -euo pipefail
here="$(cd "$(dirname "$0")" && pwd)"
repo=${1:?usage: prepare.sh guillotine-repo new-directory [reuse|control|workspace|frame]}
out=${2:?provide a new output directory}
pin=d2462d8c634f966bce325cf2b49dcff12a3a80f7
mode=${3:-reuse}
case "$mode" in reuse|control|workspace|frame) ;; *) echo 'Expected reuse, control, workspace or frame' >&2; exit 2;; esac
git -C "$repo" cat-file -e "$pin^{commit}"
mkdir -- "$out"
git -C "$repo" archive "$pin" | tar -x -C "$out"
if [[ $mode == frame || $mode == workspace ]]; then
    # The pin marks test/ export-ignore. Restore the EVMC and native JIT suites.
    mkdir -p "$out/test/jit"
    git -C "$repo" archive "${pin}:test/jit" | tar -x -C "$out/test/jit"
    git -C "$repo" show "$pin:test/evmc_test.zig" > "$out/test/evmc_test.zig"
fi
(
    cd "$out"
    # --no-index allows a standalone archive outside a Git worktree.
    git apply --no-index --whitespace=error "$here/stateful.patch"
    cp "$here/writeback.zig" src/
    if [[ $mode != control ]]; then
        git apply --no-index --whitespace=error "$here/reuse.patch"
        cp "$here/evmc_digest.zig" src/
    fi
    test -e src/writeback.zig
    grep -q 'fullDigest' src/evmc_c_api.zig && found=reuse || found=control
    if [[ $mode == workspace || $mode == frame ]]; then
        test "$found" = reuse
        git apply --no-index --whitespace=error "$here/workspace.patch"
        cp "$here/evmc_workspace.zig" src/
        grep -q 'ScratchPool' src/evmc_c_api.zig
        found=workspace
    fi
    if [[ $mode == frame ]]; then
        git apply --no-index --whitespace=error "$here/frame.patch"
        grep -q 'resetForEvmcMessage' src/evmc_c_api.zig
        git apply --no-index --whitespace=error "$here/hashed.patch"
        grep -q guillotine_evmc_execute_into_hashed_v1 src/evmc_c_api.zig
        git apply --no-index --whitespace=error "$here/prebound.patch"
        grep -q executeEvmcHostedPrebound src/evmc_c_api.zig
        found=frame
    fi
    test "$found" = "$mode"
    echo "Prepared $mode from $pin"
)
