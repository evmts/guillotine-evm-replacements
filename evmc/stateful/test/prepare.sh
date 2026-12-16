#!/usr/bin/env bash
# Ensure export-ignore cannot silently remove Zig test roots from prepared trees.
set -euo pipefail
here="$(cd "$(dirname "$0")" && pwd)"
repo=${1:?usage: prepare.sh guillotine-repo}
tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT
pin=$(sed -n 's/^pin=//p' "$here/../prepare.sh")
git -C "$repo" ls-tree -r --name-only "$pin" test/jit test/evmc_test.zig > "$tmp/files"
for root in root differential_root bench bogota_test; do
    grep -Fxq "test/jit/$root.zig" "$tmp/files"
done
grep -Fxq test/evmc_test.zig "$tmp/files"
for mode in workspace frame control reuse; do
    "$here/../prepare.sh" "$repo" "$tmp/$mode" "$mode"
    if [[ $mode == workspace || $mode == frame ]]; then
        while IFS= read -r file; do
            git -C "$repo" show "$pin:$file" | cmp - "$tmp/$mode/$file"
        done < "$tmp/files"
    else
        test ! -e "$tmp/$mode/test/jit"
    fi
done
