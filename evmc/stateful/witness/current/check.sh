#!/usr/bin/env bash
# Check the export against its two upstream commits before compiling anything.
set -euo pipefail
here=$(cd "$(dirname "$0")" && pwd)
src=${1:?usage: check.sh guillotine-repo}
pin=bca6022b68430c50177df346286a5ad6cf8e9655
tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT
out="$tmp/current"
bash "$here/prepare.sh" "$src" "$out"
if bash "$here/prepare.sh" "$src" "$out" 2>/dev/null; then
    echo "Reused an existing output directory" >&2
    exit 1
fi
# Ensure the public sources and native tests are still byte-identical.
for path in src/evmc_c_api.zig src/evmc_host_db.zig test/evmc_test.zig; do
    git -C "$src" show "$pin:$path" | cmp - "$out/$path"
done
mkdir "$tmp/native"
git -C "$src" archive "$pin:test/jit" | tar -x -C "$tmp/native"
diff -qr "$tmp/native" "$out/test/jit"
(
    cd "$out"
    shasum -a 256 -c "$here/engine.sha256"
    while read -r digest file; do
        zig ast-check "$file"
    done <"$here/engine.sha256"
    grep -q 'b.path("src/witness_api.zig")' build.zig
    grep -q '@import("witness_host_db.zig")' src/witness_api.zig
    for symbol in guillotine_evmc_execute_with_code_hash guillotine_evmc_execute_into_hashed_v1 guillotine_evmc_fast_call_v1; do
        grep -q "pub export fn $symbol(" src/witness_api.zig
    done
)
