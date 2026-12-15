// A frame's code is borrowed, address aliases are possible, and the caller can
// modify its buffer before the next call. Only full byte equality authorizes a
// hit. The selector is a hint. No account, pointer, VM state or host callback
// survives a call. Owned by Saved under the VM lock or synchronous reentry.
const std = @import("std");
const builtin = @import("builtin");
const Self = @This();
const max_code = 24576;
const sets = 64;
const ways = 4;

const has_arm_aes = builtin.cpu.arch == .aarch64 and
    std.Target.aarch64.featureSetHas(builtin.cpu.features, .aes);
const has_x86_aes = (builtin.cpu.arch == .x86_64 or builtin.cpu.arch == .x86) and
    std.Target.x86.featureSetHas(builtin.cpu.features, .aes);
const has_hw_aes = has_arm_aes or has_x86_aes;
const has_x86_avx2 = (builtin.cpu.arch == .x86_64 or builtin.cpu.arch == .x86) and
    std.Target.x86.featureSetHas(builtin.cpu.features, .avx2);

// Keep hot probe metadata (28B) and digests (128B) together per set (160B) so
// hits stay in 1-2 contiguous cache lines without a second directory lookup.
// Maintain align(2) on Self so embedding inside Saved preserves the original
// 128-byte-aligned placement of `digests` and `bytes` after align-8 fields.
const Set = struct {
    // Packed LRU order: byte 0 is MRU, byte 3 is LRU.
    order: u32 align(2) = 0x03_02_01_00,
    len: [ways]u16 = @splat(0),
    _pad: u32 align(2) = 0,
    // Bit 0 distinguishes fast-selector entries (0) from full-hash entries (1).
    // Bits 1..31 hold 31 bits of selector hash (37 bits total with set index).
    tag: [ways]u32 align(2) = @splat(0),
    hashes: [ways][32]u8 = undefined,

    inline fn wayAt(self: *const Set, comptime pos: usize) usize {
        return @intCast((self.order >> @intCast(pos * 8)) & 0xff);
    }

    inline fn promote(self: *Set, comptime pos: usize) void {
        const o = self.order;
        self.order = switch (pos) {
            0 => return,
            1 => (o & 0xFFFF_0000) | ((o & 0x0000_00FF) << 8) | ((o >> 8) & 0xFF),
            2 => (o & 0xFF00_0000) | ((o & 0x0000_FFFF) << 8) | ((o >> 16) & 0xFF),
            3 => std.math.rotl(u32, o, 8),
            else => @compileError("invalid way position"),
        };
    }

    inline fn victim(self: *const Set) usize {
        return self.wayAt(ways - 1);
    }

    // Compact any emptied ways to the LRU tail while preserving relative order
    // of remaining live entries.
    fn compactOrder(self: *Set) void {
        var next: u32 = 0;
        var slot: u6 = 0;
        inline for (0..ways) |pos| {
            const w = self.wayAt(pos);
            if (self.len[w] != 0) {
                next |= @as(u32, @intCast(w)) << @intCast(slot * 8);
                slot += 1;
            }
        }
        inline for (0..ways) |pos| {
            const w = self.wayAt(pos);
            if (self.len[w] == 0) {
                next |= @as(u32, @intCast(w)) << @intCast(slot * 8);
                slot += 1;
            }
        }
        self.order = next;
    }
};

// Bitmask of sets promoted to full-buffer selector hashing after observing a
// fast-selector blind spot. Padding places `meta` at +128 and `bytes` at +10368
// (0x2880: 128-byte aligned relative to Self so every 128-byte comparison block
// stays inside a single 128-byte Apple Silicon or two 64-byte x86 cache lines).
full_sets: u64 align(2),
_pad_head: [120]u8,
meta: [sets]Set,
bytes: [sets][ways][max_code]u8,

comptime {
    std.debug.assert(@sizeOf(Set) == 160);
    std.debug.assert(@offsetOf(Self, "bytes") % 128 == 0);
    std.debug.assert(@alignOf(Self) == 2);
}

pub fn reset(self: *Self) void {
    self.full_sets = 0;
    for (&self.meta) |*s| s.* = .{};
}

const V16 = @Vector(16, u8);
const V2 = @Vector(2, u64);

const aes_keys: [8]V16 = .{
    @bitCast(V2{ 0x9e3779b185ebca87, 0xc2b2ae3d27d4eb4f }),
    @bitCast(V2{ 0x165667b19e3779f9, 0x85ebca77c2b2ae63 }),
    @bitCast(V2{ 0x27d4eb2f165667c5, 0x9e3779b97f4a7c15 }),
    @bitCast(V2{ 0xbf58476d1ce4e5b9, 0x94d049bb133111eb }),
    @bitCast(V2{ 0xd6e8feb86659fd93, 0xa0761d6478bd642f }),
    @bitCast(V2{ 0xe7037ed1a0b428db, 0x8ebc6af09c88c6e3 }),
    @bitCast(V2{ 0x589965cc75374cc3, 0x1d8e4e27c47d124f }),
    @bitCast(V2{ 0xeb44accab455d165, 0xf1bbcdcbfa540009 }),
};

inline fn aesRound(state: V16, key: V16) V16 {
    if (comptime has_arm_aes) {
        var s = state;
        asm ("aese %[s].16b, %[k].16b\n\taesmc %[s].16b, %[s].16b"
            : [s] "+w" (s),
            : [k] "w" (key),
        );
        return s;
    } else if (comptime has_x86_aes) {
        var s = state;
        asm ("aesenc %[k], %[s]"
            : [s] "+x" (s),
            : [k] "x" (key),
        );
        return s;
    } else {
        @compileError("aesRound requires hardware AES");
    }
}

inline fn aesFold4(a0: V16, a1: V16, a2: V16, a3: V16) u64 {
    const m0 = aesRound(a0, a1);
    const m1 = aesRound(a2, a3);
    const m = aesRound(m0, m1);
    const u: V2 = @bitCast(m);
    return u[0] ^ u[1];
}

const Sig = struct {
    set: usize,
    tag: u32,
};

inline fn makeSig(h: u64, comptime is_full: bool) Sig {
    const set: usize = @intCast(h & (sets - 1));
    const upper: u32 = @truncate(h >> 6);
    const tag: u32 = if (is_full) (upper << 1) | 1 else (upper << 1);
    return .{ .set = set, .tag = tag };
}

// Fast bounded selector:
// - len <= 64: full Wyhash (100% coverage)
// - with hardware AES:
//   - 64 < len <= 128: full head+tail (100% coverage, depth-4 AES)
//   - len > 128: head [0..64) + quarters (1/4, 1/2, 3/4) + tail [len-16..len)
//     (128B across 5 cache lines, depth-4 AES)
// - portable fallback without hardware AES:
//   - 64 < len <= 96: full Wyhash (100% coverage)
//   - len > 96: head [0..48) + 1/4 + 1/2 + tail [len-16..len) (96B = 2 Wyhash blocks)
// Even deliberate collisions only affect eviction order, and every lookup
// compares at most four candidates.
inline fn fastSig(code: []const u8) Sig {
    const len = code.len;
    const h: u64 = if (len <= 64)
        std.hash.Wyhash.hash(0, code)
    else if (comptime has_hw_aes) blk: {
        const len_v: V16 = @bitCast(V2{ len, ~len });
        var a0 = aesRound(aes_keys[0] ^ len_v, code[0..16].*);
        var a1 = aesRound(aes_keys[1], code[16..32].*);
        var a2 = aesRound(aes_keys[2], code[32..48].*);
        var a3 = aesRound(aes_keys[3], code[48..64].*);
        if (len <= 128) {
            const tail = code.ptr + len - 64;
            a0 = aesRound(a0, tail[0..16].*);
            a1 = aesRound(a1, tail[16..32].*);
            a2 = aesRound(a2, tail[32..48].*);
            a3 = aesRound(a3, tail[48..64].*);
        } else {
            const q = len >> 2;
            const mid = len >> 1;
            const q3 = len - q - 16;
            a0 = aesRound(a0, code[q..][0..16].*);
            a1 = aesRound(a1, code[mid..][0..16].*);
            a2 = aesRound(a2, code[q3..][0..16].*);
            a3 = aesRound(a3, code[len - 16 ..][0..16].*);
        }
        break :blk aesFold4(a0, a1, a2, a3);
    } else blk: {
        if (len <= 96) break :blk std.hash.Wyhash.hash(len, code);
        const q = len >> 2;
        const mid = len >> 1;
        var sample: [96]u8 = undefined;
        @memcpy(sample[0..48], code[0..48]);
        @memcpy(sample[48..64], code[q..][0..16]);
        @memcpy(sample[64..80], code[mid..][0..16]);
        @memcpy(sample[80..96], code[len - 16 ..]);
        break :blk std.hash.Wyhash.hash(len, &sample);
    };
    return makeSig(h, false);
}

// Full-buffer 100%-coverage selector activated automatically for sets that
// observe a fast-selector blind spot (e.g. long shared prefixes or sparse
// differences at arbitrary offsets).
noinline fn fullSig(code: []const u8) Sig {
    const len = code.len;
    const h: u64 = if (comptime has_hw_aes) blk: {
        if (len < 128) break :blk std.hash.Wyhash.hash(len ^ 0x9e3779b97f4a7c15, code);
        const len_v: V16 = @bitCast(V2{ len, ~len });
        var a0 = aes_keys[0] ^ len_v;
        var a1 = aes_keys[1];
        var a2 = aes_keys[2];
        var a3 = aes_keys[3];
        var a4 = aes_keys[4] ^ len_v;
        var a5 = aes_keys[5];
        var a6 = aes_keys[6];
        var a7 = aes_keys[7];
        var p = code.ptr;
        var n = len >> 7;
        while (n != 0) : (n -= 1) {
            a0 = aesRound(a0, p[0..16].*);
            a1 = aesRound(a1, p[16..32].*);
            a2 = aesRound(a2, p[32..48].*);
            a3 = aesRound(a3, p[48..64].*);
            a4 = aesRound(a4, p[64..80].*);
            a5 = aesRound(a5, p[80..96].*);
            a6 = aesRound(a6, p[96..112].*);
            a7 = aesRound(a7, p[112..128].*);
            p += 128;
        }
        if ((len & 127) != 0) {
            const tail = code.ptr + len - 128;
            a0 = aesRound(a0, tail[0..16].*);
            a1 = aesRound(a1, tail[16..32].*);
            a2 = aesRound(a2, tail[32..48].*);
            a3 = aesRound(a3, tail[48..64].*);
            a4 = aesRound(a4, tail[64..80].*);
            a5 = aesRound(a5, tail[80..96].*);
            a6 = aesRound(a6, tail[96..112].*);
            a7 = aesRound(a7, tail[112..128].*);
        }
        a0 = aesRound(a0, a4);
        a1 = aesRound(a1, a5);
        a2 = aesRound(a2, a6);
        a3 = aesRound(a3, a7);
        break :blk aesFold4(a0, a1, a2, a3);
    } else std.hash.Wyhash.hash(len ^ 0x9e3779b97f4a7c15, code);
    return makeSig(h, true);
}

const CmpVec = if (has_x86_avx2) @Vector(32, u8) else V16;

inline fn diff128(pa: [*]const u8, pb: [*]const u8) CmpVec {
    if (comptime has_x86_avx2) {
        const d0 = @as(CmpVec, pa[0..32].*) ^ @as(CmpVec, pb[0..32].*);
        const d1 = @as(CmpVec, pa[32..64].*) ^ @as(CmpVec, pb[32..64].*);
        const d2 = @as(CmpVec, pa[64..96].*) ^ @as(CmpVec, pb[64..96].*);
        const d3 = @as(CmpVec, pa[96..128].*) ^ @as(CmpVec, pb[96..128].*);
        return (d0 | d1) | (d2 | d3);
    } else {
        var d: [8]V16 = undefined;
        inline for (0..8) |j| {
            const x: V16 = pa[j * 16 ..][0..16].*;
            const y: V16 = pb[j * 16 ..][0..16].*;
            d[j] = x ^ y;
        }
        return ((d[0] | d[1]) | (d[2] | d[3])) | ((d[4] | d[5]) | (d[6] | d[7]));
    }
}

inline fn sameShortBytes(a: [*]const u8, b: [*]const u8, len: usize) bool {
    if (len >= 64) {
        var acc0: V16 = @splat(0);
        var acc1: V16 = @splat(0);
        var acc2: V16 = @splat(0);
        var acc3: V16 = @splat(0);
        var i: usize = 0;
        while (i + 64 <= len) : (i += 64) {
            acc0 |= @as(V16, a[i..][0..16].*) ^ @as(V16, b[i..][0..16].*);
            acc1 |= @as(V16, a[i + 16 ..][0..16].*) ^ @as(V16, b[i + 16 ..][0..16].*);
            acc2 |= @as(V16, a[i + 32 ..][0..16].*) ^ @as(V16, b[i + 32 ..][0..16].*);
            acc3 |= @as(V16, a[i + 48 ..][0..16].*) ^ @as(V16, b[i + 48 ..][0..16].*);
        }
        if ((len & 63) != 0) {
            const t = len - 64;
            acc0 |= @as(V16, a[t..][0..16].*) ^ @as(V16, b[t..][0..16].*);
            acc1 |= @as(V16, a[t + 16 ..][0..16].*) ^ @as(V16, b[t + 16 ..][0..16].*);
            acc2 |= @as(V16, a[t + 32 ..][0..16].*) ^ @as(V16, b[t + 32 ..][0..16].*);
            acc3 |= @as(V16, a[t + 48 ..][0..16].*) ^ @as(V16, b[t + 48 ..][0..16].*);
        }
        return @reduce(.Max, (acc0 | acc1) | (acc2 | acc3)) == 0;
    }
    if (len >= 32) {
        const d0 = @as(V16, a[0..16].*) ^ @as(V16, b[0..16].*);
        const d1 = @as(V16, a[16..32].*) ^ @as(V16, b[16..32].*);
        const t = len - 32;
        const d2 = @as(V16, a[t..][0..16].*) ^ @as(V16, b[t..][0..16].*);
        const d3 = @as(V16, a[t + 16 ..][0..16].*) ^ @as(V16, b[t + 16 ..][0..16].*);
        return @reduce(.Max, (d0 | d1) | (d2 | d3)) == 0;
    }
    if (len >= 16) {
        const d0 = @as(V16, a[0..16].*) ^ @as(V16, b[0..16].*);
        const t = len - 16;
        const d1 = @as(V16, a[t..][0..16].*) ^ @as(V16, b[t..][0..16].*);
        return @reduce(.Max, d0 | d1) == 0;
    }
    if (len >= 8) {
        const a0 = std.mem.readInt(u64, a[0..8], .little);
        const b0 = std.mem.readInt(u64, b[0..8], .little);
        const a1 = std.mem.readInt(u64, a[len - 8 ..][0..8], .little);
        const b1 = std.mem.readInt(u64, b[len - 8 ..][0..8], .little);
        return ((a0 ^ b0) | (a1 ^ b1)) == 0;
    }
    if (len >= 4) {
        const a0 = std.mem.readInt(u32, a[0..4], .little);
        const b0 = std.mem.readInt(u32, b[0..4], .little);
        const a1 = std.mem.readInt(u32, a[len - 4 ..][0..4], .little);
        const b1 = std.mem.readInt(u32, b[len - 4 ..][0..4], .little);
        return ((a0 ^ b0) | (a1 ^ b1)) == 0;
    }
    if (len >= 2) {
        const a0 = std.mem.readInt(u16, a[0..2], .little);
        const b0 = std.mem.readInt(u16, b[0..2], .little);
        const a1 = std.mem.readInt(u16, a[len - 2 ..][0..2], .little);
        const b1 = std.mem.readInt(u16, b[len - 2 ..][0..2], .little);
        return ((a0 ^ b0) | (a1 ^ b1)) == 0;
    }
    return len == 0 or a[0] == b[0];
}

var test_cmp_count: usize = 0;

// Exact equality remains mandatory even on a selector hit. Both buffers can be
// unaligned; tails overlap within [0..len) and never read beyond either slice.
inline fn sameBytes(a: []const u8, b: []const u8) bool {
    if (comptime builtin.is_test) test_cmp_count += 1;
    if (a.len != b.len) return false;
    if (a.len > 256) return sameLongBytes(a.ptr, b.ptr, a.len);
    return sameShortBytes(a.ptr, b.ptr, a.len);
}

noinline fn sameBytesCold(a: [*]const u8, b: [*]const u8, len: usize) bool {
    if (comptime builtin.is_test) test_cmp_count += 1;
    if (len > 256) return sameLongBytes(a, b, len);
    return sameShortBytes(a, b, len);
}

// Exact long-buffer comparison (> 256 bytes).
// Interleaves 256 bytes per iteration across two independent 128-byte tree
// accumulators (removing per-128B horizontal reduction barriers and branches
// while keeping load/XOR scheduling tight) plus an overlapping 128-byte tail.
noinline fn sameLongBytes(a: [*]const u8, b: [*]const u8, len: usize) bool {
    var acc0: CmpVec = @splat(0);
    var acc1: CmpVec = @splat(0);
    var pa = a;
    var pb = b;
    var n = len >> 8;
    while (n != 0) : (n -= 1) {
        acc0 |= diff128(pa, pb);
        acc1 |= diff128(pa + 128, pb + 128);
        pa += 256;
        pb += 256;
    }
    if ((len & 128) != 0) {
        acc0 |= diff128(pa, pb);
    }
    if ((len & 127) != 0) {
        acc1 |= diff128(a + len - 128, b + len - 128);
    }
    // A nonzero XOR in any unsigned byte makes the maximum nonzero (UMAXV on AArch64).
    return @reduce(.Max, acc0 | acc1) == 0;
}

// One-time promotion of a set that observed a fast-selector blind spot: re-home
// its fast-domain entries to their full-hash buckets without recomputing Keccak.
noinline fn promoteSetToFull(self: *Self, src_set: usize) void {
    self.full_sets |= @as(u64, 1) << @intCast(src_set);
    const src = &self.meta[src_set];
    var emptied = false;
    inline for (0..ways) |w| {
        const entry_len = src.len[w];
        if (entry_len != 0 and (src.tag[w] & 1) == 0) {
            const stored = self.bytes[src_set][w][0..entry_len];
            const fs = fullSig(stored);
            if (fs.set == src_set) {
                src.tag[w] = fs.tag;
            } else {
                const dst = &self.meta[fs.set];
                const v = dst.victim();
                @memcpy(self.bytes[fs.set][v][0..entry_len], stored);
                dst.hashes[v] = src.hashes[w];
                dst.tag[v] = fs.tag;
                dst.len[v] = entry_len;
                dst.promote(ways - 1);
                src.len[w] = 0;
                src.tag[w] = 0;
                emptied = true;
            }
        }
    }
    if (emptied) src.compactOrder();
}

noinline fn resolveSlow(
    self: *Self,
    code: []const u8,
    fsig: Sig,
    first_tag_miss: bool,
    comptime hash: fn ([]const u8) [32]u8,
) [32]u8 {
    const s = &self.meta[fsig.set];
    var same_tag_misses: u8 = @intFromBool(first_tag_miss);
    inline for (1..ways) |pos| {
        const idx = s.wayAt(pos);
        if (s.tag[idx] == fsig.tag and s.len[idx] == code.len) {
            if (sameBytesCold(code.ptr, &self.bytes[fsig.set][idx], code.len)) {
                const digest = s.hashes[idx];
                if (comptime has_hw_aes) {
                    if (same_tag_misses != 0) {
                        self.promoteSetToFull(fsig.set);
                        return digest;
                    }
                }
                s.promote(pos);
                return digest;
            }
            same_tag_misses += 1;
        }
    }
    const digest = hash(code);
    const v = s.victim();
    if (same_tag_misses >= 2 or (same_tag_misses >= 1 and s.len[v] != 0)) {
        self.promoteSetToFull(fsig.set);
        const full = fullSig(code);
        const ts = &self.meta[full.set];
        const tv = ts.victim();
        @memcpy(self.bytes[full.set][tv][0..code.len], code);
        ts.hashes[tv] = digest;
        ts.tag[tv] = full.tag;
        ts.len[tv] = @intCast(code.len);
        ts.promote(ways - 1);
        return digest;
    }
    @memcpy(self.bytes[fsig.set][v][0..code.len], code);
    s.hashes[v] = digest;
    s.tag[v] = fsig.tag;
    s.len[v] = @intCast(code.len);
    s.promote(ways - 1);
    return digest;
}

noinline fn resolveFull(self: *Self, code: []const u8, comptime hash: fn ([]const u8) [32]u8) [32]u8 {
    const full = fullSig(code);
    const ts = &self.meta[full.set];
    inline for (0..ways) |pos| {
        const idx = ts.wayAt(pos);
        if (ts.tag[idx] == full.tag and ts.len[idx] == code.len and
            sameBytesCold(code.ptr, &self.bytes[full.set][idx], code.len))
        {
            ts.promote(pos);
            return ts.hashes[idx];
        }
    }
    const digest = hash(code);
    const tv = ts.victim();
    @memcpy(self.bytes[full.set][tv][0..code.len], code);
    ts.hashes[tv] = digest;
    ts.tag[tv] = full.tag;
    ts.len[tv] = @intCast(code.len);
    ts.promote(ways - 1);
    return digest;
}

pub fn resolve(self: *Self, code: []const u8, comptime hash: fn ([]const u8) [32]u8) [32]u8 {
    if (code.len == 0 or code.len > max_code) return hash(code);

    const fsig = fastSig(code);
    if ((self.full_sets & (@as(u64, 1) << @intCast(fsig.set))) != 0) {
        return self.resolveFull(code, hash);
    }

    const s = &self.meta[fsig.set];
    const idx = s.wayAt(0);
    const tag_match = s.tag[idx] == fsig.tag and s.len[idx] == code.len;
    if (tag_match and sameBytes(code, self.bytes[fsig.set][idx][0..code.len])) {
        return s.hashes[idx];
    }
    return self.resolveSlow(code, fsig, tag_match, hash);
}

const Probe = struct {
    var count: usize = 0;
    fn hash(bytes: []const u8) [32]u8 {
        count += 1;
        return direct(bytes);
    }
    fn direct(bytes: []const u8) [32]u8 {
        var out: [32]u8 = undefined;
        std.crypto.hash.sha3.Keccak256.hash(bytes, &out, .{});
        return out;
    }
};

fn expectValidOrders(c: *const Self) !void {
    for (&c.meta) |*s| {
        var seen: [ways]bool = @splat(false);
        var seen_empty = false;
        inline for (0..ways) |pos| {
            const w = s.wayAt(pos);
            try std.testing.expect(w < ways);
            try std.testing.expect(!seen[w]);
            seen[w] = true;
            if (s.len[w] == 0) {
                seen_empty = true;
            } else {
                // Live entries always precede empty slots in LRU order.
                try std.testing.expect(!seen_empty);
            }
        }
    }
}

test "same-bucket collisions stay safe and evict least recent in 4-way LRU order" {
    const c = try std.testing.allocator.create(Self);
    defer std.testing.allocator.destroy(c);
    c.reset();
    Probe.count = 0;

    // Construct 5 distinct buffers that genuinely collide in the same fast bucket
    // (short 32B buffers where fastSig hashes all bytes, so no promotion happens).
    var bufs: [5][32]u8 = undefined;
    const target_set: usize = 7;
    var found: usize = 0;
    var nonce: u64 = 0;
    while (found < 5) : (nonce += 1) {
        var cand: [32]u8 = @splat(0);
        std.mem.writeInt(u64, cand[0..8], nonce, .little);
        if (fastSig(&cand).set == target_set) {
            bufs[found] = cand;
            found += 1;
        }
    }

    // Sequence tests 4 fills, hit on oldest (promotes it), 5th evicts #2,
    // #1 still hits, #2 misses and evicts #3.
    const seq = [_]usize{ 0, 1, 2, 3, 0, 4, 0, 1 };
    const expected_misses = [_]usize{ 1, 2, 3, 4, 4, 5, 5, 6 };
    for (seq, expected_misses) |idx, n| {
        try std.testing.expectEqual(Probe.direct(&bufs[idx]), c.resolve(&bufs[idx], Probe.hash));
        try std.testing.expectEqual(n, Probe.count);
        try expectValidOrders(c);
    }

    // Same 4-way LRU test in full-hash mode: find 5 buffers colliding in fullSig.
    c.reset();
    Probe.count = 0;
    var fbufs: [5][512]u8 = undefined;
    var ffound: usize = 0;
    nonce = 1000;
    while (ffound < 5) : (nonce += 1) {
        var cand: [512]u8 = @splat(0x55);
        std.mem.writeInt(u64, cand[200..208], nonce, .little);
        if (fullSig(&cand).set == target_set) {
            fbufs[ffound] = cand;
            ffound += 1;
        }
    }
    // Promote their shared fast set so all 5 route through resolveFull into target_set.
    c.full_sets |= @as(u64, 1) << @intCast(fastSig(&fbufs[0]).set);
    for (seq, expected_misses) |idx, n| {
        try std.testing.expectEqual(Probe.direct(&fbufs[idx]), c.resolve(&fbufs[idx], Probe.hash));
        try std.testing.expectEqual(n, Probe.count);
        try expectValidOrders(c);
    }
    c.reset();
    _ = c.resolve(&fbufs[0], Probe.hash);
    try std.testing.expectEqual(@as(usize, 7), Probe.count);
}

test "boundaries, oversized bypass, changing code and distinct caller addresses" {
    const c = try std.testing.allocator.create(Self);
    defer std.testing.allocator.destroy(c);
    c.reset();
    var a: [max_code + 1]u8 = @splat(0x42);
    const lens = [_]usize{
        0, 1, 2, 3, 4, 7, 8, 15, 16, 17, 31, 32, 33, 63, 64, 65,
        95, 96, 97, 127, 128, 129, 135, 136, 137, 255, 256, 257,
        383, 384, 385, 511, 512, 1024, 4095, 16384, 16385, max_code, max_code + 1,
    };
    for (lens) |n| {
        Probe.count = 0;
        const other = a;
        try std.testing.expectEqual(Probe.direct(a[0..n]), c.resolve(a[0..n], Probe.hash));
        try std.testing.expectEqual(Probe.direct(other[0..n]), c.resolve(other[0..n], Probe.hash));
        try std.testing.expectEqual(@as(usize, if (n == 0 or n > max_code) 2 else 1), Probe.count);
        if (n != 0) {
            // Mutate tail byte in-place in the same buffer.
            a[n - 1] ^= 1;
            try std.testing.expectEqual(Probe.direct(a[0..n]), c.resolve(a[0..n], Probe.hash));
            // Mutate interior byte in-place (including unsampled offsets).
            if (n > 200) {
                a[199] ^= 0x80;
                try std.testing.expectEqual(Probe.direct(a[0..n]), c.resolve(a[0..n], Probe.hash));
            }
        }
        try expectValidOrders(c);
    }
}

test "short and long code equality compares every byte and unaligned tails" {
    var a: [max_code + 1]u8 = undefined;
    for (&a, 0..) |*v, i| v.* = @truncate(i);
    var b: [max_code + 3]u8 = undefined;
    const lens = [_]usize{
        0, 1, 2, 3, 4, 7, 8, 15, 16, 17, 31, 32, 33, 63, 64, 65,
        127, 128, 129, 255, 256, 257, 383, 384, 385, 511, 512, 513, 4095, 16385, max_code,
    };
    for (lens) |n| {
        const left = a[1..][0..n];
        const right = b[3..][0..n];
        @memcpy(right, left);
        try std.testing.expect(sameBytes(left, right));
        if (n == 0) continue;
        try std.testing.expect(!sameBytes(left, right[0 .. n - 1]));
        for (0..n) |i| {
            if (n > 512 and i >= 256 and i < n - 256 and i % 127 != 0) continue;
            right[i] ^= 0x80;
            try std.testing.expect(!sameBytes(left, right));
            right[i] ^= 0x80;
        }
    }
}

test "long equality rejects each bit in each vector lane across 256B and tail boundaries" {
    for ([_]usize{ 257, 385, 515 }) |len| {
        const a = try std.testing.allocator.alloc(u8, len);
        defer std.testing.allocator.free(a);
        const b = try std.testing.allocator.alloc(u8, len);
        defer std.testing.allocator.free(b);
        @memset(a, 0xa5);
        @memcpy(b, a);
        for (0..len) |pos| {
            for (0..8) |bit| {
                b[pos] = a[pos] ^ (@as(u8, 1) << @intCast(bit));
                try std.testing.expect(!sameBytes(a, b));
            }
            b[pos] = a[pos];
        }
        try std.testing.expect(sameBytes(a, b));
    }
}

test "shared prefixes and sparse random offsets eliminate 5+ way collision cliff" {
    const c = try std.testing.allocator.create(Self);
    defer std.testing.allocator.destroy(c);

    var prng = std.Random.DefaultPrng.init(0x1215_5ea1);
    const rand = prng.random();

    const tmpl = try std.testing.allocator.alloc(u8, 16384);
    defer std.testing.allocator.free(tmpl);
    rand.bytes(tmpl);

    const group = try std.testing.allocator.alloc([16384]u8, 8);
    defer std.testing.allocator.free(group);

    // Disjoint contracts with shared prefixes across short and long prefix lengths.
    for ([_]usize{ 16, 32, 64, 128, 256, 1024, 12000 }) |prefix| {
        c.reset();
        Probe.count = 0;
        for (0..8) |k| {
            @memcpy(&group[k], tmpl);
            for (0..20) |j| group[k][prefix + j] = rand.int(u8);
        }
        for (0..8) |k| {
            try std.testing.expectEqual(Probe.direct(&group[k]), c.resolve(&group[k], Probe.hash));
        }
        try std.testing.expectEqual(@as(usize, 8), Probe.count);
        // Pass 2 must hit all 8 without eviction cliff.
        for (0..8) |k| {
            try std.testing.expectEqual(Probe.direct(&group[k]), c.resolve(&group[k], Probe.hash));
        }
        try std.testing.expectEqual(@as(usize, 8), Probe.count);
        try expectValidOrders(c);
    }

    // Sparse 1-byte differences at random offsets across 16 KiB.
    for (0..8) |_| {
        c.reset();
        Probe.count = 0;
        rand.bytes(tmpl);
        for (0..8) |k| {
            @memcpy(&group[k], tmpl);
            const off = rand.uintLessThan(usize, 16384);
            group[k][off] ^= @as(u8, @intCast((k % 7) + 1));
        }
        for (0..8) |k| {
            try std.testing.expectEqual(Probe.direct(&group[k]), c.resolve(&group[k], Probe.hash));
        }
        const after_pass1 = Probe.count;
        for (0..8) |k| {
            try std.testing.expectEqual(Probe.direct(&group[k]), c.resolve(&group[k], Probe.hash));
        }
        try std.testing.expectEqual(after_pass1, Probe.count);
        try expectValidOrders(c);
    }
}

test "promotion preserves live full-domain entries and rejects single-bit in-place mutations" {
    const c = try std.testing.allocator.create(Self);
    defer std.testing.allocator.destroy(c);
    c.reset();
    Probe.count = 0;

    var buf_a: [512]u8 = @splat(0x11);
    var buf_b: [512]u8 = @splat(0x11);
    var buf_c: [512]u8 = @splat(0x11);
    buf_b[300] = 0x22;
    buf_c[300] = 0x33;

    // Populate two fast-domain colliding entries and trigger promotion on the 3rd.
    const ha = c.resolve(&buf_a, Probe.hash);
    const hb = c.resolve(&buf_b, Probe.hash);
    const hc = c.resolve(&buf_c, Probe.hash);
    try std.testing.expectEqual(Probe.direct(&buf_a), ha);
    try std.testing.expectEqual(Probe.direct(&buf_b), hb);
    try std.testing.expectEqual(Probe.direct(&buf_c), hc);
    try std.testing.expectEqual(@as(usize, 3), Probe.count);
    try expectValidOrders(c);

    // All three must now hit cleanly with zero extra Keccak misses.
    try std.testing.expectEqual(ha, c.resolve(&buf_a, Probe.hash));
    try std.testing.expectEqual(hb, c.resolve(&buf_b, Probe.hash));
    try std.testing.expectEqual(hc, c.resolve(&buf_c, Probe.hash));
    try std.testing.expectEqual(@as(usize, 3), Probe.count);

    // Single-bit in-place mutation of the exact same buffer must miss and match Keccak.
    buf_b[301] ^= 1;
    try std.testing.expectEqual(Probe.direct(&buf_b), c.resolve(&buf_b, Probe.hash));
    try std.testing.expectEqual(@as(usize, 4), Probe.count);
    try expectValidOrders(c);
}

test "broad randomized differential equivalence across sizes, shared prefixes and mutable buffers" {
    const c = try std.testing.allocator.create(Self);
    defer std.testing.allocator.destroy(c);
    c.reset();

    var prng = std.Random.DefaultPrng.init(0x9e37_79b9_7f4a_7c15);
    const rand = prng.random();

    // Maintain a pool of 24 mutable buffers of varied sizes plus 1 reused scratch buffer.
    var pool: [24][]u8 = undefined;
    const pool_sizes = [_]usize{
        1, 7, 16, 31, 45, 64, 65, 96, 127, 128, 129, 255,
        256, 257, 384, 512, 1024, 2048, 4096, 8192, 12288, 16384, 20000, max_code,
    };
    for (0..pool.len) |i| {
        pool[i] = try std.testing.allocator.alloc(u8, pool_sizes[i]);
        rand.bytes(pool[i]);
    }
    defer for (pool) |p| std.testing.allocator.free(p);

    // Force a shared-prefix family inside the pool to exercise promotion alongside normal entries.
    var shared_family: [6][2048]u8 = undefined;
    rand.bytes(&shared_family[0]);
    for (1..shared_family.len) |k| {
        shared_family[k] = shared_family[0];
        shared_family[k][600 + k * 13] ^= @as(u8, @intCast(k));
    }

    const reused = try std.testing.allocator.alloc(u8, max_code + 32);
    defer std.testing.allocator.free(reused);
    rand.bytes(reused);

    for (0..1200) |step| {
        if (step % 400 == 0) c.reset();
        const mode = rand.uintLessThan(u8, 10);
        const slice: []const u8 = switch (mode) {
            0...3 => blk: {
                // Repeat an existing contract from the pool (mostly hits).
                const idx = rand.uintLessThan(usize, pool.len);
                break :blk pool[idx];
            },
            4, 5 => blk: {
                // Shared-prefix family (triggers full-mode promotion & steady hits).
                const idx = rand.uintLessThan(usize, shared_family.len);
                break :blk &shared_family[idx];
            },
            6, 7 => blk: {
                // In-place 1-byte mutation of a pool buffer (same pointer!).
                const idx = rand.uintLessThan(usize, pool.len);
                const off = rand.uintLessThan(usize, pool[idx].len);
                pool[idx][off] ^= @as(u8, 1) << @intCast(rand.uintLessThan(u8, 8));
                break :blk pool[idx];
            },
            8 => blk: {
                // Random slice in the reused scratch buffer at an unaligned offset.
                const off = rand.uintLessThan(usize, 17);
                const len = rand.uintLessThan(usize, 4096);
                if (len > 0) reused[off + rand.uintLessThan(usize, len)] ^= 0x5a;
                break :blk reused[off .. off + len];
            },
            else => blk: {
                // Empty or oversized bypass.
                const len: usize = if (rand.boolean()) 0 else max_code + 1 + rand.uintLessThan(usize, 16);
                break :blk reused[0..len];
            },
        };
        test_cmp_count = 0;
        const got = c.resolve(slice, Probe.hash);
        try std.testing.expect(test_cmp_count <= ways);
        const want = Probe.direct(slice);
        try std.testing.expectEqual(want, got);
        if (step % 50 == 0) try expectValidOrders(c);
    }
    try expectValidOrders(c);
}

test "four-way bounded comparison limit holds under 5+ way fast and full contention" {
    const c = try std.testing.allocator.create(Self);
    defer std.testing.allocator.destroy(c);
    c.reset();

    // 6 distinct 256B buffers colliding in the same bucket (fast mode), then
    // 6 distinct 1024B buffers colliding in the same bucket (full mode).
    var fast6: [6][256]u8 = undefined;
    var found: usize = 0;
    var nonce: u64 = 0;
    while (found < 6) : (nonce += 1) {
        var tmp: [256]u8 = @splat(0x33);
        std.mem.writeInt(u64, tmp[0..8], nonce, .little);
        if (fastSig(&tmp).set == 11) {
            fast6[found] = tmp;
            found += 1;
        }
    }
    for (0..18) |i| {
        const buf = &fast6[i % 6];
        test_cmp_count = 0;
        try std.testing.expectEqual(Probe.direct(buf), c.resolve(buf, Probe.hash));
        try std.testing.expect(test_cmp_count <= ways);
    }

    c.reset();
    var full6: [6][1024]u8 = undefined;
    found = 0;
    nonce = 5000;
    while (found < 6) : (nonce += 1) {
        var tmp: [1024]u8 = @splat(0x77);
        std.mem.writeInt(u64, tmp[300..308], nonce, .little);
        if (fullSig(&tmp).set == 19) {
            full6[found] = tmp;
            found += 1;
        }
    }
    for (0..18) |i| {
        const buf = &full6[i % 6];
        test_cmp_count = 0;
        try std.testing.expectEqual(Probe.direct(buf), c.resolve(buf, Probe.hash));
        try std.testing.expect(test_cmp_count <= ways);
    }
    try expectValidOrders(c);
}

test "Saved embedding preserves allocator ownership and fieldParentPtr alignment" {
    const Dispatch = struct { ptr: usize = 0 };
    const Saved = struct { dispatch: Dispatch, digests: Self };
    const saved = try std.testing.allocator.create(Saved);
    defer std.testing.allocator.destroy(saved);
    saved.dispatch = .{ .ptr = 42 };
    saved.digests.reset();
    const data: *anyopaque = &saved.dispatch;
    const cache: *Dispatch = @ptrCast(@alignCast(data));
    const parent: *Saved = @fieldParentPtr("dispatch", cache);
    try std.testing.expectEqual(saved, parent);
    const code = "hello evm bytecode";
    try std.testing.expectEqual(Probe.direct(code), parent.digests.resolve(code, Probe.hash));
}
