#!/usr/bin/env python3
"""Adversarial parity & integrity verifier for v3 and v4 direct stateful ABI.

Usage:
  python3 -B test_adversarial.py <candidate_lib> [--baseline <baseline_lib>]

Without --baseline, verifies v3 vs v4 self-parity plus exact semantic assertions
across all 13 suites. With --baseline, also asserts bit-for-bit parity against
the baseline shared library on every suite.
"""
import argparse
import ctypes as c
import os
import sys
from collections import Counter
from pathlib import Path

if not __debug__:
    raise SystemExit("Run without -O so assertions execute")
assert "GUILLOTINE_NO_KECCAK_CACHE" not in os.environ

u = c.c_uint64
p = c.c_void_p
HostFn = c.CFUNCTYPE(c.c_ssize_t, p, c.c_uint32, p, p, p, c.c_size_t)

# Minimal pure-Python Ethereum Keccak-256 (pad 0x01) for independent verification.
RC = [
    0x0000000000000001, 0x0000000000008082, 0x800000000000808A, 0x8000000080008000,
    0x000000000000808B, 0x0000000080000001, 0x8000000080008081, 0x8000000000008009,
    0x000000000000008A, 0x0000000000000088, 0x0000000080008009, 0x000000008000000A,
    0x000000008000808B, 0x800000000000008B, 0x8000000000008089, 0x8000000000008003,
    0x8000000000008002, 0x8000000000000080, 0x000000000000800A, 0x800000008000000A,
    0x8000000080008081, 0x8000000000008080, 0x0000000080000001, 0x8000000080008008,
]
ROT = [
    [0, 36, 3, 41, 18], [1, 44, 10, 45, 2], [62, 6, 43, 15, 61],
    [28, 55, 25, 21, 56], [27, 20, 39, 8, 14],
]
MASK64 = (1 << 64) - 1


def rol64(x, n):
    return ((x << n) | (x >> (64 - n))) & MASK64


def keccak256(data: bytes) -> bytes:
    rate = 136
    padded = bytearray(data)
    padded.append(0x01)
    while len(padded) % rate != 0:
        padded.append(0x00)
    padded[-1] |= 0x80
    st = [[0] * 5 for _ in range(5)]
    for off in range(0, len(padded), rate):
        block = padded[off : off + rate]
        for i in range(rate // 8):
            lane = int.from_bytes(block[8 * i : 8 * i + 8], "little")
            st[i % 5][i // 5] ^= lane
        for rc in RC:
            C = [st[x][0] ^ st[x][1] ^ st[x][2] ^ st[x][3] ^ st[x][4] for x in range(5)]
            D = [C[(x - 1) % 5] ^ rol64(C[(x + 1) % 5], 1) for x in range(5)]
            for x in range(5):
                for y in range(5):
                    st[x][y] ^= D[x]
            B = [[0] * 5 for _ in range(5)]
            for x in range(5):
                for y in range(5):
                    B[y][(2 * x + 3 * y) % 5] = rol64(st[x][y], ROT[x][y])
            for x in range(5):
                for y in range(5):
                    st[x][y] = B[x][y] ^ ((~B[(x + 1) % 5][y] & MASK64) & B[(x + 2) % 5][y])
            st[0][0] ^= rc
    out = bytearray()
    for i in range(4):
        out.extend(st[i % 5][i // 5].to_bytes(8, "little"))
    return bytes(out)


EMPTY_CODE_HASH = keccak256(b"")
assert EMPTY_CODE_HASH.hex() == "c5d2460186f7233c927e7db2dcc703c0e500b653ca82273b7bfad8045d85a470"


def w(i: int) -> bytes:
    return i.to_bytes(32, "big")


def a(i: int) -> bytes:
    return i.to_bytes(20, "big")


def meta(bal: int, nonce: int) -> bytes:
    return w(bal) + nonce.to_bytes(8, "big")


def load_lib(path: Path, has_v4: bool):
    lib = c.CDLL(str(path))
    lib.nm_new.restype = p
    lib.nm_free.argtypes = [p]
    lib.nm_free.restype = None
    lib.nm_execute_osaka_v3.argtypes = [p, HostFn, p, p, p, p, u, p, u]
    lib.nm_execute_osaka_v3.restype = c.c_int
    if has_v4:
        lib.nm_execute_osaka_v4.argtypes = [p, HostFn, p, p, p, p, u, p, u, p]
        lib.nm_execute_osaka_v4.restype = c.c_int
    lib.nm_stats_v1.argtypes = [p]
    lib.nm_stats_v1.restype = None
    lib.nm_no_llvm_v1.restype = c.c_int
    assert lib.nm_no_llvm_v1() == 1
    st = (u * 24)()
    lib.nm_stats_v1(st)
    assert list(st)[:13] == [131072, 87, 1, 1, 1, 0, 2, 256, 500000, 512, 512, 2048, 67108864], list(st)
    return lib


def run_one(
    lib,
    worker,
    program: bytes,
    accounts: dict,
    *,
    use_v4: bool = False,
    root_addr: int = 0x1001,
    caller_addr: int = 0x1003,
    value: int = 0,
    gas: int = 5_000_000,
    flags: int = 0,
    warm=(),
    input_data: bytes = b"",
    fail_op=None,
    cancel_after=None,
    corrupt_code_hash=None,
    corrupt_code_bytes=None,
    inconsistent_op17=False,
    corrupt_op3_copy_len=None,
    top_hash_override=None,
    busy_reenter=False,
):
    counts = Counter()
    effects = []
    outputs = []
    errors = []
    op17_calls = [0]

    code_hashes = {}
    for addr_k, acc in accounts.items():
        code = acc.get("code", b"")
        code_hashes[addr_k] = keccak256(code) if code else EMPTY_CODE_HASH

    words = w(1) + w(100) + bytes(256) + w(root_addr) + w(caller_addr) + w(value) + b"".join(w(z) for z in warm)
    eff_flags = flags | (4 if use_v4 else 0) | (8 if cancel_after is not None else 0)

    @HostFn
    def host(_, op, addr_ptr, key_ptr, data_ptr, n):
        try:
            counts[f"op{op}"] += 1
            if fail_op == op:
                return -1
            if op == 20:
                assert use_v4 and cancel_after is not None
                return 1 if counts["op20"] >= cancel_after else 0
            if op == 15:
                payload = c.string_at(data_ptr, n) if n else b""
                outputs.append(payload)
                return 1
            addr_i = int.from_bytes(c.string_at(addr_ptr, 20), "big") if addr_ptr else None
            acc = accounts.get(addr_i)
            if op == 1:
                if busy_reenter and not counts["busy"]:
                    counts["busy"] += 1
                    tmp = (u * 16)(gas, 0, 0, 0, eff_flags)
                    if use_v4:
                        rc2 = lib.nm_execute_osaka_v4(worker, host, None, tmp, words, program, len(program), None, 0, None)
                    else:
                        rc2 = lib.nm_execute_osaka_v3(worker, host, None, tmp, words, program, len(program), None, 0)
                    assert rc2 == -1
                if acc is None:
                    return 0
                c.memmove(data_ptr, meta(acc.get("bal", 0), acc.get("nonce", 0)), 40)
                return 1
            if op == 18:
                bal = acc.get("bal", 0) if acc is not None else 0
                c.memmove(data_ptr, w(bal), 32)
                return 1
            if op == 22:
                if n < 32:
                    return -1
                req_min = int.from_bytes(c.string_at(data_ptr, 32), "big")
                bal = acc.get("bal", 0) if acc is not None else 0
                c.memmove(data_ptr, w(bal), 32)
                return 1 if bal >= req_min else 0
            if op == 21:
                if n != 41:
                    return -1
                payload = c.string_at(data_ptr, 41)
                flags_b = payload[0]
                if flags_b & 0xC0:
                    return -1
                bal_add = bool(flags_b & 0x01)
                bal_sub = bool(flags_b & 0x02)
                nonce_set = bool(flags_b & 0x04)
                nonce_inc = bool(flags_b & 0x08)
                orig_absent = bool(flags_b & 0x20)
                if (bal_add and bal_sub) or (nonce_set and nonce_inc):
                    return -1
                bal_delta = int.from_bytes(payload[1:33], "big")
                nonce_val = int.from_bytes(payload[33:41], "big")
                cur_bal = acc.get("bal", 0) if acc is not None else 0
                cur_nonce = acc.get("nonce", 0) if acc is not None else 0
                if orig_absent:
                    if bal_sub or nonce_inc:
                        return -1
                    new_bal, new_nonce = bal_delta, nonce_val
                    if new_bal == 0 and new_nonce == 0:
                        return 1
                else:
                    new_bal = cur_bal + bal_delta if bal_add else (cur_bal - bal_delta if bal_sub else cur_bal)
                    assert new_bal >= 0, (addr_i, cur_bal, bal_delta)
                    new_nonce = cur_nonce + nonce_val if nonce_inc else (nonce_val if nonce_set else cur_nonce)
                # Normalize op 21 to post-tx account state for exact parity comparison vs v3/baseline op 6.
                effects.append((6, addr_i, meta(new_bal, new_nonce).hex()))
                return 1
            if op == 19:
                if acc is None:
                    return 1
                dead = acc.get("bal", 0) == 0 and acc.get("nonce", 0) == 0 and len(acc.get("code", b"")) == 0
                return 1 if dead else 0
            if op == 16:
                if corrupt_code_hash is not None and addr_i == corrupt_code_hash[0]:
                    c.memmove(data_ptr, corrupt_code_hash[1], 32)
                    return 1
                ch = code_hashes.get(addr_i, EMPTY_CODE_HASH)
                if ch == EMPTY_CODE_HASH:
                    return 0
                c.memmove(data_ptr, ch, 32)
                return 1
            if op == 17:
                op17_calls[0] += 1
                code = acc.get("code", b"") if acc is not None else b""
                if corrupt_code_bytes is not None and addr_i == corrupt_code_bytes[0]:
                    code = corrupt_code_bytes[1]
                if inconsistent_op17 and op17_calls[0] == 2:
                    code = code[:-1]
                if data_ptr and len(code) <= n and len(code) > 0:
                    c.memmove(data_ptr, code, len(code))
                    counts["bytes"] += len(code)
                    counts["copy"] += 1
                return len(code)
            if op == 2:
                slot_k = int.from_bytes(c.string_at(key_ptr, 32), "big")
                val = acc.get("storage", {}).get(slot_k, 0) if acc is not None else 0
                c.memmove(data_ptr, w(val), 32)
                return 1
            if op == 3:
                code = acc.get("code", b"") if acc is not None else b""
                if data_ptr:
                    if corrupt_op3_copy_len is not None and addr_i == corrupt_op3_copy_len[0]:
                        bad_n = corrupt_op3_copy_len[1]
                        copy_n = min(len(code), n, max(0, bad_n))
                        if copy_n:
                            c.memmove(data_ptr, code, copy_n)
                        return bad_n
                    assert len(code) == n
                    if n:
                        c.memmove(data_ptr, code, n)
                    counts["bytes"] += n
                    counts["copy"] += 1
                return len(code)
            if op == 5:
                if acc is None:
                    return 0
                return 1 if (acc.get("has_storage", False) or any(v != 0 for v in acc.get("storage", {}).values())) else 0
            if op == 6:
                payload = c.string_at(data_ptr, n)
                if acc is not None and payload == meta(acc.get("bal", 0), acc.get("nonce", 0)):
                    counts["unchanged_op6"] += 1
                    return 1
                effects.append((op, addr_i, payload.hex()))
                return 1
            if op in (7, 8, 9, 10, 11, 12, 13, 14):
                payload = c.string_at(data_ptr, n) if n else b""
                topics = b""
                if 10 <= op <= 14 and op > 10:
                    topics = c.string_at(key_ptr, 32 * (op - 10))
                effects.append((op, addr_i, topics.hex() + ":" + payload.hex() if topics else payload.hex()))
                return 1
            raise ValueError(f"unexpected op {op}")
        except BaseException as e:
            errors.append(repr(e))
            return -1

    info = (u * 16)(gas, 0, 0, 0, eff_flags, len(warm))
    inp_ptr = c.cast(c.c_char_p(input_data), p) if input_data else None
    if use_v4:
        if top_hash_override is not None:
            th = top_hash_override
        else:
            th = keccak256(program) if (program and not (flags & 2)) else None
        th_buf = (c.c_ubyte * 32)(*th) if th is not None else None
        rc = lib.nm_execute_osaka_v4(worker, host, None, info, words, program, len(program), inp_ptr, len(input_data), th_buf)
    else:
        rc = lib.nm_execute_osaka_v3(worker, host, None, info, words, program, len(program), inp_ptr, len(input_data))
    assert not errors, errors
    return {
        "rc": rc,
        "gas_used": gas - info[1],
        "refund": info[2],
        "frames": info[3],
        "ctx_reads": (info[4] >> 32) & 0x1F,
        "output": [o.hex() for o in outputs],
        "effects": sorted(effects),
        "native": info[11],
        "compiles": info[12],
        "hits": info[9],
        "counts": dict(counts),
    }


def norm(res):
    return {k: res[k] for k in ("rc", "gas_used", "refund", "frames", "output", "effects")}


def assert_parity(name, base_lib, cand_lib, program, accounts, **kw):
    wb = base_lib.nm_new() if base_lib is not None else None
    wc3 = cand_lib.nm_new()
    wc4 = cand_lib.nm_new()
    try:
        rb = run_one(base_lib, wb, program, accounts, use_v4=False, **kw) if base_lib is not None else None
        rc3 = run_one(cand_lib, wc3, program, accounts, use_v4=False, **kw)
        rc4 = run_one(cand_lib, wc4, program, accounts, use_v4=True, **kw)
        assert norm(rc3) == norm(rc4), f"[{name}] v3 vs v4 mismatch:\nV3={norm(rc3)}\nV4={norm(rc4)}"
        if rb is not None:
            assert norm(rb) == norm(rc3), f"[{name}] baseline vs v3 mismatch:\nBASE={norm(rb)}\nV3={norm(rc3)}"
        return rb, rc3, rc4
    finally:
        if wb is not None:
            base_lib.nm_free(wb)
        cand_lib.nm_free(wc3)
        cand_lib.nm_free(wc4)


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("candidate", type=Path, help="Path to candidate libguillotine_stateful.{so,dylib}")
    parser.add_argument("--baseline", type=Path, default=None, help="Optional baseline v3 libguillotine_stateful for differential parity")
    args = parser.parse_args()

    base = load_lib(args.baseline.resolve(), has_v4=False) if args.baseline else None
    cand = load_lib(args.candidate.resolve(), has_v4=True)
    x = bytes.fromhex

    # 1. Changing code at same address across roots (no stale address cache)
    wb = base.nm_new() if base else None
    wc3, wc4 = cand.nm_new(), cand.nm_new()
    try:
        caller_prog = x("60205f5f5f5f60445af160205260405ff3")
        d_target = x("60995f5260205ff3")
        variants = [
            (x("602a5f5260205ff3") + bytes(2000), (w(0x2A) + w(1)).hex()),
            (x("602b5f5260205ff3") + bytes(2000), (w(0x2B) + w(1)).hex()),
            (b"", (w(0) + w(1)).hex()),
            (x("ef0100") + a(0x45), (w(0x99) + w(1)).hex()),
            (x("602c5f5260205ff3") + bytes(2000), (w(0x2C) + w(1)).hex()),
            (x("602a5f5260205ff3") + bytes(2000), (w(0x2A) + w(1)).hex()),
        ]
        for idx, (code_44, exp_out) in enumerate(variants):
            accs = {
                0x1001: {"bal": 100, "nonce": 1, "code": caller_prog},
                0x44: {"bal": 50, "nonce": 1, "code": code_44},
                0x45: {"bal": 10, "nonce": 1, "code": d_target},
            }
            rb = run_one(base, wb, caller_prog, accs, use_v4=False) if base else None
            rc3 = run_one(cand, wc3, caller_prog, accs, use_v4=False)
            rc4 = run_one(cand, wc4, caller_prog, accs, use_v4=True)
            assert norm(rc3) == norm(rc4), (idx, norm(rc3), norm(rc4))
            assert rc4["rc"] == 0 and rc4["output"] == [exp_out], (idx, rc4)
            if rb is not None:
                assert norm(rb) == norm(rc4), (idx, norm(rb), norm(rc4))
            if idx == 5:
                assert rc4["counts"].get("op17", 0) == 0, rc4["counts"]
                assert rc4["counts"].get("op1", 0) == 0, rc4["counts"]
                assert rc4["counts"].get("op6", 0) == 0, rc4["counts"]
        print("PASS 1: Changing code & EIP-7702 toggle at same address across roots")
    finally:
        if wb is not None:
            base.nm_free(wb)
        cand.nm_free(wc3)
        cand.nm_free(wc4)

    # 2. Aliased addresses with identical 24 KiB code returning ADDRESS (0x30)
    leaf_addr = x("305f5260205ff3") + bytes(24569)
    call_aliases = bytearray(x("5f"))
    for tgt in range(0x70, 0x78):
        call_aliases.extend(bytes([0x60, 32, 0x5F, 0x5F, 0x5F, 0x5F, 0x60, tgt, 0x5A, 0xF1, 0x50, 0x5F, 0x51, 0x01]))
    call_aliases.extend(x("5f5260205ff3"))
    accs_alias = {0x1001: {"bal": 100, "nonce": 1, "code": bytes(call_aliases)}}
    for tgt in range(0x70, 0x78):
        accs_alias[tgt] = {"bal": 1, "nonce": 1, "code": leaf_addr}
    _, _, rc4 = assert_parity("aliases-address", base, cand, bytes(call_aliases), accs_alias)
    assert rc4["output"] == [w(sum(range(0x70, 0x78))).hex()]
    assert rc4["counts"].get("op16", 0) == 8 and rc4["counts"].get("op17", 0) == 1, rc4["counts"]
    assert rc4["counts"].get("op1", 0) == 0 and rc4["counts"].get("op6", 0) == 0, rc4["counts"]
    print("PASS 2: 8 aliased addresses (24 KiB) -> 1 op17 miss, 7 op16 hits, exact ADDRESS identity")

    # 3. DELEGATECALL & CALLCODE context isolation
    del_code = x("30600155385f524760205260405ff3") + bytes(500)
    dc_caller = x("60405f5f5f60445af45060015460405260605ff3")
    cc_caller = x("60405f5f5f5f60445af25060015460405260605ff3")
    accs_dc = {
        0x1001: {"bal": 777, "nonce": 2, "code": dc_caller},
        0x44: {"bal": 999, "nonce": 1, "code": del_code},
    }
    _, _, r_dc = assert_parity("delegatecall-ctx", base, cand, dc_caller, accs_dc)
    _, _, r_cc = assert_parity("callcode-ctx", base, cand, cc_caller, accs_dc)
    exp_dc = (w(len(del_code)) + w(777) + w(0x1001)).hex()
    assert r_dc["output"] == [exp_dc] and r_cc["output"] == [exp_dc]
    print("PASS 3: DELEGATECALL & CALLCODE executing address vs code source isolation")

    # 4. EIP-7702 matrix
    eoa_del = x("ef0100") + a(0x45)
    eoa_chain = x("ef0100") + a(0x46)
    eoa_pre = x("ef0100") + a(0x04)
    impl_45 = x("305f5260205ff3") + bytes(1024)
    accs_7702 = {
        0x1001: {"bal": 100, "nonce": 1, "code": b""},
        0x44: {"bal": 10, "nonce": 1, "code": eoa_del},
        0x45: {"bal": 20, "nonce": 1, "code": impl_45},
        0x46: {"bal": 30, "nonce": 1, "code": eoa_del},
        0x47: {"bal": 40, "nonce": 1, "code": eoa_chain},
        0x48: {"bal": 50, "nonce": 1, "code": eoa_pre},
    }
    p_ext = x("60443b5f5260443f60205260175f604060443c60605ff3")
    _, _, rc4 = assert_parity("eip7702-extcode", base, cand, p_ext, accs_7702)
    assert rc4["counts"].get("op1", 0) == 0 and rc4["counts"].get("op6", 0) == 0, rc4["counts"]
    p_hash_only = x("60443f5f5260205ff3")
    _, _, rc4 = assert_parity("eip7702-extcodehash-only", base, cand, p_hash_only, accs_7702)
    assert rc4["output"] == [keccak256(eoa_del).hex()]
    assert rc4["counts"].get("op16", 0) == 1 and rc4["counts"].get("op17", 0) == 0 and rc4["counts"].get("op1", 0) == 0
    p_call_del = x("60205f5f5f5f60445af160205260405ff3")
    _, _, rc4 = assert_parity("eip7702-call", base, cand, p_call_del, accs_7702)
    assert rc4["output"] == [(w(0x44) + w(1)).hex()]
    p_call_chain = x("60205f5f5f5f60475af15f5260205ff3")
    _, _, rc4 = assert_parity("eip7702-chained", base, cand, p_call_chain, accs_7702)
    assert rc4["output"] == [w(0).hex()]
    p_call_pre = x("60aa5f526020602060205f5f60485af16040523d60605260805ff3")
    assert_parity("eip7702-precompile-del", base, cand, p_call_pre, accs_7702)
    print("PASS 4: EIP-7702 EXTCODE*, CALL, chained delegation, precompile delegation parity")

    # 5. EXTCODEHASH across all 6 account states
    contract_code = x("60015f5260205ff3") + bytes(4096)
    for kind, acc, exp_hash in [
        ("missing", None, bytes(32)),
        ("empty", {"bal": 0, "nonce": 0, "code": b""}, bytes(32)),
        ("storage-only", {"bal": 0, "nonce": 0, "code": b"", "has_storage": True}, bytes(32)),
        ("live-eoa", {"bal": 1, "nonce": 0, "code": b""}, EMPTY_CODE_HASH),
        ("nonce-eoa", {"bal": 0, "nonce": 5, "code": b""}, EMPTY_CODE_HASH),
        ("contract", {"bal": 0, "nonce": 0, "code": contract_code}, keccak256(contract_code)),
    ]:
        accs = {0x1001: {"bal": 100, "nonce": 1, "code": p_hash_only}}
        if acc is not None:
            accs[0x44] = acc
        _, _, rc4 = assert_parity(f"extcodehash-{kind}", base, cand, p_hash_only, accs)
        assert rc4["output"] == [exp_hash.hex()], (kind, rc4)
        assert rc4["counts"].get("op17", 0) == 0 and rc4["counts"].get("op1", 0) == 0 and rc4["counts"].get("op6", 0) == 0
    print("PASS 5: EXTCODEHASH exact EIP-1052 parity across all 6 states with 0 code copies & 0 op1")

    # 6. CREATE / CREATE2, nested revert, EIP-7610 collision, zero op5 on absent target
    init_deploy = x("6760555f5260205ff35f5260086018f3")
    p_create = (
        b"\x6f" + init_deploy + x("5f52601060105ff0")
        + x("8060205f5f5f5f855af150")
        + x("803b602052803f60405260605260805ff3")
    )
    accs_cr = {0x1001: {"bal": 1000, "nonce": 1, "code": p_create}}
    _, _, rc4 = assert_parity("create-deploy-and-call", base, cand, p_create, accs_cr)
    assert rc4["counts"].get("op5", 0) == 0, f"v4 should skip op5 on absent CREATE target: {rc4['counts']}"
    p_create_rev = b"\x6f" + init_deploy + x("5f52601060105ff05f5260205ffd")
    p_parent_cr = x("60205f5f5f5f60445af1505f513b5f5260205ff3")
    accs_cr_rev = {
        0x1001: {"bal": 1000, "nonce": 1, "code": p_parent_cr},
        0x44: {"bal": 1000, "nonce": 1, "code": p_create_rev},
    }
    _, _, rc4 = assert_parity("create-nested-revert", base, cand, p_parent_cr, accs_cr_rev)
    assert rc4["effects"] == [], rc4["effects"]
    c2_hash = keccak256(b"\xff" + a(0x1001) + w(0) + EMPTY_CODE_HASH)
    c2_addr = int.from_bytes(c2_hash[12:], "big")
    p_c2 = x("5f5f5f5ff55f5260205ff3")
    accs_c2_coll = {
        0x1001: {"bal": 1000, "nonce": 1, "code": p_c2},
        c2_addr: {"bal": 0, "nonce": 0, "code": b"", "has_storage": True},
    }
    _, _, rc4 = assert_parity("create2-eip7610-collision", base, cand, p_c2, accs_c2_coll)
    assert rc4["output"] == [w(0).hex()]
    print("PASS 6: CREATE/CREATE2 deploy+call, nested revert, EIP-7610 collision, zero op5 on absent target")

    # 7. Tier 2 JIT inline SLOAD/SSTORE/TLOAD/TSTORE + child revert
    jit_prefix = x("5f620a000052") + x("5f50") * 128
    p_stor = jit_prefix + x(
        "5f546001015f55"
        "5f546001015f55"
        "60636001555f600155"
        "607b60075d60075c"
        "60205f5f5f5f60455af150"
        "5f546020525f5260405ff3"
    )
    child_rev_stor = x("60ff5f5560ee60075d5f5ffd")
    wb = base.nm_new() if base else None
    wc3, wc4 = cand.nm_new(), cand.nm_new()
    try:
        for i in range(6):
            accs_st = {
                0x1001: {"bal": 500, "nonce": 1, "code": p_stor, "storage": {0: 10 + i}},
                0x45: {"bal": 50, "nonce": 1, "code": child_rev_stor, "storage": {0: 7}},
            }
            rb = run_one(base, wb, p_stor, accs_st, use_v4=False) if base else None
            rc3 = run_one(cand, wc3, p_stor, accs_st, use_v4=False)
            rc4 = run_one(cand, wc4, p_stor, accs_st, use_v4=True)
            assert norm(rc3) == norm(rc4), (i, norm(rc3), norm(rc4))
            assert rc4["output"] == [(w(123) + w(12 + i)).hex()], (i, rc4)
            if rb is not None:
                assert norm(rb) == norm(rc4), (i, norm(rb), norm(rc4))
        assert rc4["native"] == 1, f"Expected JIT native execution: {rc4}"
        print("PASS 7: Tier 2 JIT inline SLOAD/SSTORE/TLOAD/TSTORE + child revert parity")
    finally:
        if wb is not None:
            base.nm_free(wb)
        cand.nm_free(wc3)
        cand.nm_free(wc4)

    # 8. Reentrant balance round-trip -> net-zero change emits 0 op6 and 0 op21
    p_bounce_child = x("5f5f5f5f60016110015af15f5260205ff3")
    p_bounce_root = x("3460155760205f5f5f600160445af15f5260205ff35b00")
    accs_bounce = {
        0x1001: {"bal": 100, "nonce": 1, "code": p_bounce_root},
        0x44: {"bal": 42, "nonce": 1, "code": p_bounce_child},
    }
    _, _, rc4 = assert_parity("balance-roundtrip-reentry", base, cand, p_bounce_root, accs_bounce)
    assert rc4["counts"].get("op6", 0) == 0 and rc4["counts"].get("op21", 0) == 0, f"Net-zero balance change should emit 0 op6/op21: {rc4['counts']}"
    assert rc4["counts"].get("op1", 0) == 0, f"Lazy value round-trip should emit 0 op1: {rc4['counts']}"
    print("PASS 8: Reentrant balance round-trip (net-zero change emits 0 op1/op6/op21)")

    # 9. Fail-closed integrity checks (v3 + v4)
    w_fc = cand.nm_new()
    try:
        caller_prog = x("60205f5f5f5f60445af160205260405ff3")
        good_code = x("602a5f5260205ff3")
        bad_hash = bytes([0x11] * 32)
        accs_fc = {
            0x1001: {"bal": 100, "nonce": 1, "code": caller_prog},
            0x44: {"bal": 10, "nonce": 1, "code": good_code},
        }
        # 9a: v4 op16 nonempty hash + op17 empty bytes -> fail closed
        r = run_one(cand, w_fc, caller_prog, accs_fc, use_v4=True, corrupt_code_bytes=(0x44, b""))
        assert r["rc"] == -1 and r["output"] == [], r
        # 9b: v4 op16 wrong hash vs op17 bytes -> fail closed
        r = run_one(cand, w_fc, caller_prog, accs_fc, use_v4=True, corrupt_code_hash=(0x44, bad_hash))
        assert r["rc"] == -1 and r["output"] == [], r
        # 9c: v4 inconsistent length between two op17 calls (>32 KiB) -> fail closed
        big_code = x("602a5f5260205ff3") + bytes(40000)
        accs_big = {0x1001: {"bal": 100, "nonce": 1, "code": caller_prog}, 0x44: {"bal": 10, "nonce": 1, "code": big_code}}
        r = run_one(cand, w_fc, caller_prog, accs_big, use_v4=True, inconsistent_op17=True)
        assert r["rc"] == -1 and r["output"] == [], r
        # 9d: v4 top-level wrong hash hint on cold miss AND warm hit -> fail closed
        r = run_one(cand, w_fc, caller_prog, accs_fc, use_v4=True)
        assert r["rc"] == 0
        r = run_one(cand, w_fc, caller_prog, accs_fc, use_v4=True, top_hash_override=bad_hash)
        assert r["rc"] == -1, r
        cached_hash = keccak256(caller_prog)
        r = run_one(cand, w_fc, good_code, accs_fc, use_v4=True, top_hash_override=cached_hash)
        assert r["rc"] == -1, r
        # 9e: v4 host errors on ops 16..20 -> -1 (never -8)
        for fop, prog, kw in [
            (16, caller_prog, {}),
            (17, x("60205f5f5f5f60455af15000"), {}),
            (18, x("6044315000"), {}),
            (19, x("60993f5000"), {}),
            (20, x("00"), {"cancel_after": 999}),
            (21, x("5f5f5f5f600460445af15000"), {}),
            (22, x("5f5f5f5f600460445af15000"), {}),
        ]:
            accs_e = {
                0x1001: {"bal": 100, "nonce": 1, "code": prog},
                0x44: {"bal": 10, "nonce": 1, "code": good_code},
                0x45: {"bal": 10, "nonce": 1, "code": x("60995f5260205ff3")},
            }
            r = run_one(cand, w_fc, prog, accs_e, use_v4=True, fail_op=fop, **kw)
            assert r["rc"] == -1, (fop, r)
        # 9f: busy worker reentry refused cleanly
        r = run_one(cand, w_fc, x("6044315000"), accs_fc, use_v4=False, busy_reenter=True)
        assert r["rc"] == 0 and r["counts"]["busy"] == 1, r
        # 9g: v3 truncated & oversized op3 code copies -> fail closed (matching evmts/guillotine d2462d8c)
        for bad_len in (0, 3, len(good_code) - 1, len(good_code) + 1):
            r = run_one(cand, w_fc, caller_prog, accs_fc, use_v4=False, corrupt_op3_copy_len=(0x44, bad_len))
            assert r["rc"] == -1 and r["output"] == [], (bad_len, r)
        print("PASS 9: All fail-closed v3 + v4 integrity & host-error checks")
    finally:
        cand.nm_free(w_fc)

    # 10. Mid-execution speculative cancellation (v4, flags & 8)
    w_can = cand.nm_new()
    try:
        loop_prog = x("6127105b60019003806003575060425f5260205ff3")
        accs_l = {0x1001: {"bal": 100, "nonce": 1, "code": loop_prog}}
        r_can = run_one(cand, w_can, loop_prog, accs_l, use_v4=True, cancel_after=2)
        assert r_can["rc"] == -8 and r_can["output"] == [] and r_can["effects"] == [], r_can
        assert r_can["counts"].get("op20", 0) == 2, r_can["counts"]
        r_ok = run_one(cand, w_can, loop_prog, accs_l, use_v4=True)
        assert r_ok["rc"] == 0 and r_ok["output"] == [w(0x42).hex()] and r_ok["counts"].get("op20", 0) == 0, r_ok

        child_sstore = x("60015f5500")
        chain_prog = x("60205f5f5f5f60445af150") * 20 + x("00")
        accs_ch = {
            0x1001: {"bal": 100, "nonce": 1, "code": chain_prog},
            0x44: {"bal": 10, "nonce": 1, "code": child_sstore},
        }
        r_ch = run_one(cand, w_can, chain_prog, accs_ch, use_v4=True, cancel_after=4)
        assert r_ch["rc"] == -8 and r_ch["effects"] == [] and r_ch["frames"] < 10, r_ch
        r_ch_ok = run_one(cand, w_can, chain_prog, accs_ch, use_v4=True)
        assert r_ch_ok["rc"] == 0 and r_ch_ok["frames"] == 21, r_ch_ok
        print("PASS 10: Mid-loop & mid-call-chain speculative cancellation (-8) + clean worker reuse")
    finally:
        cand.nm_free(w_can)

    # 11. Eviction pressure (> 4,200 unique contracts across roots, exceeding 4,096 max_entries)
    w_ev = cand.nm_new()
    try:
        for i in range(4200):
            prog = b"\x61" + i.to_bytes(2, "big") + x("5f5260205ff3")
            r = run_one(cand, w_ev, prog, {0x1001: {"bal": 1, "nonce": 1, "code": prog}}, use_v4=True)
            assert r["rc"] == 0 and r["output"] == [w(i).hex()], (i, r)
        prog0 = b"\x61\x00\x00" + x("5f5260205ff3")
        r0 = run_one(cand, w_ev, prog0, {0x1001: {"bal": 1, "nonce": 1, "code": prog0}}, use_v4=True)
        assert r0["rc"] == 0 and r0["output"] == [w(0).hex()]
        print("PASS 11: WorkerCodeStore eviction under 4,200 unique contracts + clean re-admission")
    finally:
        cand.nm_free(w_ev)

    # 12. Lazy v4 value transfer (op 21/22), EXTCODEHASH/BALANCE after credit, pre-funded CREATE2, and SELFDESTRUCT
    # 12a: CALL(value=4) to alive & absent accounts -> 0 op1, 0 op6, op22 >= 1, op21 == 2
    p_val_alive = x("60205f5f5f600460445af160205260405ff3")
    p_val_absent = x("60205f5f5f600460995af160205260405ff3")
    accs_val = {
        0x1001: {"bal": 500, "nonce": 1, "code": p_val_alive},
        0x44: {"bal": 77, "nonce": 1, "code": x("345f5260205ff3")},
    }
    _, _, rc4 = assert_parity("v4-value-call-alive", base, cand, p_val_alive, accs_val)
    assert rc4["counts"].get("op1", 0) == 0 and rc4["counts"].get("op6", 0) == 0, rc4["counts"]
    assert rc4["counts"].get("op22", 0) == 1 and rc4["counts"].get("op21", 0) == 2, rc4["counts"]
    _, _, rc4 = assert_parity("v4-value-call-absent", base, cand, p_val_absent, accs_val)
    assert rc4["counts"].get("op1", 0) == 0 and rc4["counts"].get("op6", 0) == 0, rc4["counts"]
    assert rc4["counts"].get("op22", 0) == 1 and rc4["counts"].get("op21", 0) == 2, rc4["counts"]

    # 12b: Credit absent 0x99 with 4 wei, then query EXTCODEHASH(0x99) == EMPTY_CODE_HASH and BALANCE(0x99) == 4
    p_val_observe = x("5f5f5f5f600460995af15060993f5f526099316020524760405260605ff3")
    _, _, rc4 = assert_parity("v4-value-absent-extcodehash-balance", base, cand, p_val_observe, accs_val)
    assert rc4["output"] == [(EMPTY_CODE_HASH + w(4) + w(496)).hex()], rc4
    # 0x99 was already proven dead (balance == 0) via op 19; SELFBALANCE(0x1001) still calls op 18 after op 22.
    assert rc4["counts"].get("op1", 0) == 0 and rc4["counts"].get("op18", 0) == 1, rc4["counts"]

    # 12c: Insufficient balance CALL & CALLCODE -> exact gas refund & 0 op21
    p_val_insuff = x("60205f5f5f6103e760445af160205260405ff3")
    p_cc_insuff = x("60205f5f5f6103e760445af260205260405ff3")
    p_cc_ok = x("60205f5f5f600460445af260205260405ff3")
    _, _, rc4 = assert_parity("v4-value-call-insuff", base, cand, p_val_insuff, accs_val)
    assert rc4["counts"].get("op21", 0) == 0 and rc4["counts"].get("op1", 0) == 0, rc4["counts"]
    _, _, rc4 = assert_parity("v4-callcode-insuff", base, cand, p_cc_insuff, accs_val)
    assert rc4["counts"].get("op21", 0) == 0 and rc4["counts"].get("op1", 0) == 0, rc4["counts"]
    _, _, rc4 = assert_parity("v4-callcode-ok", base, cand, p_cc_ok, accs_val)
    assert rc4["counts"].get("op22", 0) == 1 and rc4["counts"].get("op1", 0) == 0, rc4["counts"]

    # 12d: Reverted child value transfer rolls back pending_balances completely (0 op21)
    p_val_rev_child = x("5f5f5f5f600460995af1505f5ffd")
    p_val_rev_root = x("5f5f5f5f5f60445af15060993f5f5260993160205260405ff3")
    accs_val_rev = {
        0x1001: {"bal": 500, "nonce": 1, "code": p_val_rev_root},
        0x44: {"bal": 100, "nonce": 1, "code": p_val_rev_child},
    }
    _, _, rc4 = assert_parity("v4-value-child-revert", base, cand, p_val_rev_root, accs_val_rev)
    assert rc4["effects"] == [] and rc4["output"] == [(bytes(32) + w(0)).hex()], rc4
    assert rc4["counts"].get("op21", 0) == 0 and rc4["counts"].get("op1", 0) == 0, rc4["counts"]

    # 12e: Lazy credit to future CREATE2 target, then CREATE2 deploys with additional endowment
    c2_init = x("600160005360016000f3")  # 10 bytes: deploys 0x01
    c2_target_hash = keccak256(b"\xff" + a(0x1001) + w(9) + keccak256(c2_init))
    c2_target = int.from_bytes(c2_target_hash[12:], "big")
    p_prefund_c2 = (
        b"\x73" + a(c2_target)
        + x("5f5f5f5f6004855af150")
        + x("69600160005360016000f35f526009600a60166006f5")
        + x("80316020525f5260405ff3")
    )
    accs_pfc2 = {0x1001: {"bal": 500, "nonce": 1, "code": p_prefund_c2}}
    _, _, rc4 = assert_parity("v4-prefund-then-create2", base, cand, p_prefund_c2, accs_pfc2)
    assert rc4["output"] == [(w(c2_target) + w(10)).hex()], rc4

    # 12f: SELFDESTRUCT matrix (pre-existing -> alive, pre-existing -> absent, pre-existing -> self, zero-bal -> absent, same-tx CREATE+SELFDESTRUCT)
    for sd_name, sd_prog, sd_bal in [
        ("sd-existing-alive", x("6044ff"), 500),
        ("sd-existing-absent", x("6099ff"), 500),
        ("sd-existing-self", x("611001ff"), 500),
        ("sd-zero-absent", x("6099ff"), 0),
        ("sd-create-child", x("636044ff5f526003601d600af05f5260205ff3"), 500),
        ("sd-create-selfburn", x("6130ff5f526002601e600af05f5260205ff3"), 500),
    ]:
        accs_sd = {
            0x1001: {"bal": sd_bal, "nonce": 1, "code": sd_prog},
            0x44: {"bal": 77, "nonce": 1, "code": x("00")},
        }
        _, _, rc4 = assert_parity(sd_name, base, cand, sd_prog, accs_sd)
        if sd_name in ("sd-existing-alive", "sd-existing-absent", "sd-existing-self", "sd-zero-absent"):
            assert rc4["counts"].get("op1", 0) == 0 and rc4["counts"].get("op6", 0) == 0, (sd_name, rc4["counts"])
        if sd_name == "sd-zero-absent":
            assert rc4["counts"].get("op19", 0) == 0 and rc4["counts"].get("op21", 0) == 0, rc4["counts"]
    print("PASS 12: Lazy v4 value transfer (op21/22), EXTCODEHASH/BALANCE, prefunded CREATE2, & SELFDESTRUCT matrix")

    # 13. Exact 5-bit BlockContextReads tracking across Tier 0, Tier 1, Tier 2 JIT, and nested OutOfGas
    w_ctx = cand.nm_new()
    try:
        for label, prog_hex, exp_mask in [
            ("none", "602a5f5260205ff3", 0),
            ("coinbase", "415f5260205ff3", 1),
            ("timestamp", "425f5260205ff3", 2),
            ("gaslimit", "455f5260205ff3", 4),
            ("prevrandao", "445f5260205ff3", 8),
            ("number-only", "435f5260205ff3", 0),
            ("all4", "414244455050505000", 15),
        ]:
            p_ctx = x(prog_hex)
            r = run_one(cand, w_ctx, p_ctx, {0x1001: {"bal": 10, "nonce": 1, "code": p_ctx}}, use_v4=True)
            assert r["rc"] == 0 and r["ctx_reads"] == exp_mask, (label, exp_mask, r)
        # Nested child OutOfGas caught by succeeding parent -> OutOfGas bit (16) set!
        p_child_oog = x("5b5f56")
        p_parent_catch = x("5f5f5f5f5f6044610100f15f5260205ff3")
        r_oog = run_one(
            cand,
            w_ctx,
            p_parent_catch,
            {
                0x1001: {"bal": 10, "nonce": 1, "code": p_parent_catch},
                0x44: {"bal": 10, "nonce": 1, "code": p_child_oog},
            },
            use_v4=True,
        )
        assert r_oog["rc"] == 0 and r_oog["output"] == [w(0).hex()] and r_oog["ctx_reads"] == 16, r_oog
        # Tier 2 JIT compiled contract reading TIMESTAMP (2nd call executes native=1) -> still reports bit 2!
        jit_ts = x("61ffff5b600190038060035750" + "600150" * 82 + "425f5260205ff3")
        for i in range(3):
            r_j = run_one(cand, w_ctx, jit_ts, {0x1001: {"bal": 10, "nonce": 1, "code": jit_ts}}, use_v4=True)
            assert r_j["rc"] == 0 and r_j["ctx_reads"] == 2, (i, r_j)
        assert r_j["native"] == 1, f"Expected Tier 2 JIT execution on jit_ts: {r_j}"
        print("PASS 13: Exact 5-bit BlockContextReads across Tier 0, Tier 1, Tier 2 JIT, and nested OutOfGas")
    finally:
        cand.nm_free(w_ctx)

    print("ALL 13 ADVERSARIAL SUITES PASSED!")


if __name__ == "__main__":
    main()
