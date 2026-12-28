#!/usr/bin/env python3
"""Worker lifecycle, multi-thread concurrency, thread migration, and mutable-buffer tests."""
import concurrent.futures as cf
import ctypes as c
import hashlib
import os
import sys
import threading
from pathlib import Path

if not __debug__:
    raise SystemExit("Run without -O so assertions execute")
assert "GUILLOTINE_NO_KECCAK_CACHE" not in os.environ

u, p = c.c_uint64, c.c_void_p
HostFn = c.CFUNCTYPE(c.c_ssize_t, p, c.c_uint32, p, p, p, c.c_size_t)

lib = c.CDLL(str(Path(sys.argv[1]).resolve()))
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


def stats():
    r = (u * 24)()
    lib.nm_stats_v1(r)
    return list(r)


assert lib.nm_no_llvm_v1() == 1 and lib.nm_keccak_state() == 0
assert stats()[:13] == [131072, 87, 1, 1, 1, 0, 2, 256, 500000, 512, 512, 2048, 67108864]
assert not any(stats()[13:])

hexcode = bytes.fromhex


def word(n: int) -> bytes:
    return n.to_bytes(32, "big")


def ret(v: int) -> bytes:
    return b"\x61" + v.to_bytes(2, "big") + hexcode("5f5260205ff3")


hot = hexcode("61ffff5b600190038060035750" + "600150" * 82 + "465f5260205ff3")
reads = hexcode("611002315f525f5460205260405ff3")
call_prog = hexcode("60205f5f5f5f6110025af160205260405ff3")


class Worker:
    def __init__(self):
        self.w = lib.nm_new()
        assert self.w
        self.native = self.compiles = self.calls = 0
        self.digest = hashlib.sha256()

    def close(self):
        if self.w:
            lib.nm_free(self.w)
            self.w = None

    def go(self, code, i, expect=None, rc=0, chain=1, child=b"", fail=None, flags=0):
        data, events, errors = [], [], []

        @HostFn
        def host(_, op, a, k, d, n):
            try:
                addr = int.from_bytes(c.string_at(a, 20), "big") if a else None
                if op == fail:
                    return -1
                if op == 1:
                    assert n == 40
                    c.memmove(d, word(i + 9) + (i % 65536).to_bytes(8, "big"), 40)
                    return 1
                if op == 2:
                    assert n == 32
                    c.memmove(d, word(i + 11), 32)
                    return 1
                if op == 3:
                    val = child if addr == 0x1002 else b""
                    if d:
                        assert len(val) == n
                        if n:
                            c.memmove(d, val, n)
                    return len(val)
                if op == 5:
                    return 0
                assert op in (6, 7, 8, 9, 10, 11, 12, 13, 14, 15)
                payload = c.string_at(d, n) if n else b""
                if op == 15:
                    data.append(payload)
                events.append((op, addr, payload))
                return 1
            except BaseException as e:
                errors.append(e)
                return -1

        env = word(chain) + word(i) + bytes(8 * 32) + word(0x1001) + word(0x1003) + word(0)
        info = (u * 16)(4000000, 0, 0, 0, flags)
        status = lib.nm_execute_osaka_v3(self.w, host, None, info, env, code, len(code), None, 0)
        assert not errors, errors
        assert status == rc, (i, status, rc, list(info), data)
        if status < 0:
            self.close()
            return
        assert info[3] and info[10] and not info[14] and info[11] <= info[3]
        if expect is not None:
            assert data == [expect], (i, data, expect)
        self.calls += 1
        self.native += info[11]
        self.compiles += info[12]
        assert info[8] == self.calls
        self.digest.update(repr((i, status, info[1], info[2], info[3], events)).encode())
        return list(info), events


def test_boundary():
    w = Worker()
    try:
        a = w.go(hot, 1, word(1))[0]
        b = w.go(hot, 2, word(2), chain=2)[0]
        assert not a[11] and b[11:13] == [1, 1]
        for i in range(1, 65):
            w.go(ret(i), i, word(i))
        c0 = w.go(hot, 4, word(4), chain=4)[0]
        assert c0[11:13] == [1, 0], c0
        assert w.go(hot, 6, word(2**255 + 1), chain=2**255 + 1)[0][11] == 0
        assert w.go(hot, 7, word(7), chain=7)[0][11] == 1
        print(f"PASS boundary: calls={w.calls} native={w.native} compiles={w.compiles}")
    finally:
        w.close()


def test_mixed_threads():
    def mixed(seed):
        w = Worker()
        try:
            for j in range(160):
                i = 1000 * seed + j
                w.go(ret(i), i, word(i))
                w.go(reads, i, word(i + 9) + word(i + 11))
                child = hexcode("60165f55") + ret(i)
                reverted = bool(j % 2)
                if reverted:
                    child = child[:-1] + b"\xfd"
                info, events = w.go(call_prog, i, word(i) + word(int(not reverted)), child=child)
                assert info[3] == 2
                assert [e for e in events if e[0] == 8] == ([] if reverted else [(8, 0x1002, word(0) + word(i + 11) + word(22))])
                _, events = w.go(hexcode("60015f555f5ffd"), i, b"", rc=12)
                assert all(op != 8 for op, _, _ in events)
                if j % 40 == 0:
                    w.go(hot, i, word(i), chain=i)
            for length in (24576, 49152, 49153):
                w.go(ret(length).ljust(length, b"\x00"), length, word(length))
            return w.calls, w.native, w.compiles
        finally:
            w.close()

    with cf.ThreadPoolExecutor(max_workers=4) as pool:
        results = list(pool.map(mixed, range(1, 5)))
    assert all(compiles == 1 and native >= 3 for _, native, compiles in results), results
    print(f"PASS 4-thread concurrent mixed execution: {results}")


def test_thread_migration():
    w = Worker()
    ids = set()

    def epoch(i):
        ids.add(threading.get_ident())
        n = i * 1000
        for j in range(64):
            w.go(ret(n + j), n + j, word(n + j))
        conditions = w.go(hot, n, word(i + 10), chain=i + 10)[0]
        assert conditions[11] == int(i != 0)
        w.go(reads, n, word(n + 9) + word(n + 11))
        x, events = w.go(hexcode("5f5f5500"), n, b"")
        assert x[2] == 4800 and [e for e in events if e[0] == 8] == [(8, 0x1001, word(0) + word(n + 11) + word(0))]
        w.go(hexcode("60015f5d5f5c5f5260205ff3"), n, word(1))
        w.go(hexcode("5f5c5f5260205ff3"), n, word(0))
        child = hexcode("475f5260205ff3")
        w.go(call_prog, n, word(n + 9) + word(1), child=child)

    try:
        with cf.ThreadPoolExecutor(1) as a, cf.ThreadPoolExecutor(1) as b:
            for i in range(16):
                (a if i % 2 else b).submit(epoch, i).result()
        assert len(ids) == 2 and w.compiles == 1
        print(f"PASS thread migration: threads={len(ids)} calls={w.calls} native={w.native} compiles={w.compiles}")
    finally:
        w.close()


def test_mutable_buffer_ownership():
    w = Worker()
    buf = c.create_string_buffer(1024)

    def program(j, warm):
        v = word((j << 252) + 0x42)
        literal = word((j << 249) + 0xAB)
        prefix = hexcode("61ffff5b600190038060035750") if warm else b""
        code = prefix + bytes([0x7F]) + v + hexcode("5f5260206103e06020394360405260605ff3")
        return code.ljust(992, b"\x01") + literal, v + literal

    try:
        for i in range(12):
            for j in (1, 2):
                code, expected = program(j, j == 2)
                c.memmove(buf, code, 1024)
                info = w.go(buf, i, expected + word(i))[0]
                if j == 2:
                    assert info[11] == int(i != 0), (i, info)
                c.memset(buf, 0xA5, 1024)
            for j in range(64):
                k = i * 64 + j
                c.memmove(buf, ret(k).ljust(1024, b"\x00"), 1024)
                w.go(buf, k, word(k))
        assert w.compiles == 1 and w.native == 11
        print(f"PASS mutable single-buffer ownership across 12 epochs: calls={w.calls} native={w.native}")
    finally:
        w.close()


def test_busy_refusal_and_host_failure():
    w = Worker()
    try:
        for i in range(63):
            w.go(ret(i), i, word(i))
        nested = []

        @HostFn
        def reenter(_, op, a, k, d, n):
            if op != 15 or nested:
                return -1
            nested.append(None)
            info = (u * 16)(4000000)
            inner = ret(65535)
            nested[0] = lib.nm_execute_osaka_v3(w.w, reenter, None, info, bytes(416), inner, len(inner), None, 0)
            return -1

        out = (u * 16)(4000000)
        outer = ret(1234)
        result = lib.nm_execute_osaka_v3(w.w, reenter, None, out, bytes(416), outer, len(outer), None, 0)
        assert result == -1 and nested == [-1], (result, nested)
    finally:
        w.close()

    for fail_op in (2, 8):
        w2 = Worker()
        try:
            for i in range(64):
                w2.go(ret(i), i, word(i))
            w2.go(hexcode("60165f5500"), 500, rc=-1, fail=fail_op)
            assert not w2.w
        finally:
            w2.close()
    print("PASS busy-worker refusal & fatal host failure disposal")


if __name__ == "__main__":
    test_boundary()
    test_mixed_threads()
    test_thread_migration()
    test_mutable_buffer_ownership()
    test_busy_refusal_and_host_failure()
    st = stats()
    assert st[13] > 0 and st[14] >= st[15] > 0 and st[18] == 0, st
    print("ALL LIFECYCLE TESTS PASSED!", st)
