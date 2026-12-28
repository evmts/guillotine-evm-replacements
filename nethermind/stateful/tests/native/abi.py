#!/usr/bin/env python3
"""Verify the direct stateful v3 + v4 ABI contract on libguillotine_stateful.{so,dylib}."""
import ctypes as c
import os
import sys
from pathlib import Path

if not __debug__:
    raise SystemExit("Run without -O so assertions execute")
assert "GUILLOTINE_NO_KECCAK_CACHE" not in os.environ

u = c.c_uint64
p = c.c_void_p
HostFn = c.CFUNCTYPE(c.c_ssize_t, p, c.c_uint32, p, p, p, c.c_size_t)

lib_path = Path(sys.argv[1]).resolve()
lib = c.CDLL(str(lib_path))
lib.nm_new.restype = p
lib.nm_free.argtypes = [p]
lib.nm_free.restype = None
lib.nm_execute_osaka_v3.argtypes = [p, HostFn, p, p, p, p, u, p, u]
lib.nm_execute_osaka_v3.restype = c.c_int
lib.nm_execute_osaka_v4.argtypes = [p, HostFn, p, p, p, p, u, p, u, p]
lib.nm_execute_osaka_v4.restype = c.c_int
lib.nm_stats_v1.argtypes = [p]
lib.nm_stats_v1.restype = None
lib.nm_no_llvm_v1.restype = c.c_int
lib.nm_keccak_state.restype = c.c_int

assert lib.nm_no_llvm_v1() == 1
st = (u * 24)()
lib.nm_stats_v1(st)
assert list(st)[:13] == [131072, 87, 1, 1, 1, 0, 2, 256, 500000, 512, 512, 2048, 67108864], list(st)


def one(code, gas, chain, fail=False, use_v4=False):
    worker = lib.nm_new()
    assert worker
    data = []

    @HostFn
    def host(_, op, a, k, d, n):
        if op == 15:
            data.append(c.string_at(d, n) if n else b"")
            return 1
        return -1 if fail else 0

    try:
        words = chain.to_bytes(32, "big") + bytes(12 * 32)
        flags = 4 if use_v4 else 0
        info = (u * 16)(gas, 999, 999, 999, flags, 0, 0, 0, 0, 0)
        if use_v4:
            rc = lib.nm_execute_osaka_v4(worker, host, None, info, words, code, len(code), None, 0, None)
        else:
            rc = lib.nm_execute_osaka_v3(worker, host, None, info, words, code, len(code), None, 0)
        return rc, info[1], data
    finally:
        lib.nm_free(worker)


# 1. Full 256-bit CHAINID across v3 and v4
for use_v4 in (False, True):
    for chain in (1, (1 << 255) + 256, (1 << 256) - 1):
        rc, left, data = one(bytes.fromhex("465f5260205ff3"), 100000, chain, use_v4=use_v4)
        assert rc == 0 and data == [chain.to_bytes(32, "big")] and left == 99985, (use_v4, rc, left, data)
    rc, left, data = one(b"\x00", 10**12 + 1, 1, use_v4=use_v4)
    assert rc < 0 and left == 0 and not data
    rc, left, data = one(bytes.fromhex("5f5400"), 100000, 1, fail=True, use_v4=use_v4)
    assert rc < 0 and left == 0 and not data

# Null pointer guards
w_guard = lib.nm_new()
assert w_guard
@HostFn
def noop_host(_, op, a, k, d, n):
    return 0
try:
    info = (u * 16)(100000)
    words = (1).to_bytes(32, "big") + bytes(12 * 32)
    assert lib.nm_execute_osaka_v3(w_guard, noop_host, None, info, words, None, 1, None, 0) == -1
    assert lib.nm_execute_osaka_v4(w_guard, noop_host, None, info, words, None, 1, None, 0, None) == -1
    assert lib.nm_execute_osaka_v4(None, noop_host, None, info, words, b"\x00", 1, None, 0, None) == -1
finally:
    lib.nm_free(w_guard)
lib.nm_free(None)
print("PASS: 256-bit CHAINID, gas/host error rejection, and null-pointer guards (v3+v4)")

# 2. Keccak TLS cache lifecycle & bypass rejection
assert lib.nm_keccak_state() == 0
digest = bytes.fromhex("290decd9548b62a8d60345a988386fc84ba6bc95484008f6362f93160ef3e563")
for expected in (1, 2):
    rc, left, data = one(bytes.fromhex("60205f205f5260205ff3"), 100000, 1, use_v4=True)
    assert rc == 0 and data == [digest] and lib.nm_keccak_state() == expected, (rc, data, lib.nm_keccak_state())
os.environ["GUILLOTINE_NO_KECCAK_CACHE"] = ""
assert lib.nm_keccak_state() == -2 and not lib.nm_new()
del os.environ["GUILLOTINE_NO_KECCAK_CACHE"]
print("PASS: Keccak TLS cache lifecycle (0 -> 1 -> 2) and bypass rejection")

# 3. Warm Tier 2 native entry must never truncate a later 256-bit CHAINID
code = bytes.fromhex("61ffff5b600190038060035750" + "600150" * 82 + "465f5260205ff3")
worker = lib.nm_new()
assert worker
outputs = []

@HostFn
def observe(_, op, a, k, d, n):
    if op == 15:
        outputs.append(c.string_at(d, n) if n else b"")
        return 1
    return 0

try:
    gas_left = set()
    for i, chain in enumerate([7, 8, 2**255 + 19, 9]):
        words = chain.to_bytes(32, "big") + bytes(12 * 32)
        info = (u * 16)(4000000, 0, 0, 0, 4)
        assert lib.nm_execute_osaka_v4(worker, observe, None, info, words, code, len(code), None, 0, None) == 0
        assert outputs[-1] == chain.to_bytes(32, "big") and info[3] == 1
        assert info[11] == int(info[10] and i in (1, 3)), list(info)
        assert info[12] == int(info[10] and i == 1)
        gas_left.add(info[1])
    assert len(gas_left) == 1
    print(f"PASS: Tier 2 warm CHAINID guard (tier2={info[10]}, gas_left={info[1]})")
finally:
    lib.nm_free(worker)

# 4. 131-slot batched storage publication, rollback, and partial-batch failure
def publication(revert=False, reject=False, use_v4=True):
    changes = b"".join(bytes((0x60, i + 1, 0x60, i, 0x55)) for i in range(129))
    prog = changes + bytes.fromhex("60815450602a6082555f608255") + (bytes.fromhex("5f5ffd") if revert else b"\x00")
    batches = []
    reads = []

    @HostFn
    def callbacks(_, op, a, k, d, n):
        if op == 2:
            reads.append(int.from_bytes(c.string_at(k, 32), "big"))
            c.memset(d, 0, n)
        if op == 8:
            data = c.string_at(d, n)
            batches.append([int.from_bytes(data[j : j + 32], "big") for j in range(0, n, 32)])
            if reject and len(batches) == 2:
                return -1
        return 0

    w = lib.nm_new()
    assert w
    try:
        info = (u * 16)(10000000, 0, 0, 0, 4 if use_v4 else 0)
        if use_v4:
            rc = lib.nm_execute_osaka_v4(w, callbacks, None, info, bytes(13 * 32), prog, len(prog), None, 0, None)
        else:
            rc = lib.nm_execute_osaka_v3(w, callbacks, None, info, bytes(13 * 32), prog, len(prog), None, 0)
        assert reads == list(range(131)), (rc, len(reads))
        if reject:
            assert rc < 0 and len(batches) == 2
        elif revert:
            assert rc == 12 and not batches
        else:
            assert rc == 0 and [len(b) for b in batches] == [192, 192, 3]
            assert sum(batches, []) == [v for i in range(129) for v in (i, 0, i + 1)]
    finally:
        lib.nm_free(w)


for use_v4 in (False, True):
    publication(use_v4=use_v4)
    publication(revert=True, use_v4=use_v4)
    publication(reject=True, use_v4=use_v4)
print("PASS: 131-slot batched storage publication (64/64/1), rollback, and fail-closed rejection (v3+v4)")
