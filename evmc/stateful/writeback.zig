const std = @import("std");
const builtin = @import("builtin");
const t = @import("evmc_types.zig");
const Ctx = ?*t.EvmcHostContext;
pub const Load = *const fn (Ctx, *const [20]u8, *const [32]u8, *[32]u8, *[32]u8) callconv(.c) c_int;
pub const Apply = *const fn (Ctx, *const [20]u8, [*]const u8, usize) callconv(.c) c_int;
pub const Config = struct { load: Load, apply: ?Apply };
pub const Stats = extern struct {
    enabled: u64 = 0,
    batched: u64 = 0,
    frames: u64 = 0,
    misses: u64 = 0,
    hits: u64 = 0,
    stores: u64 = 0,
    batches: u64 = 0,
    published: u64 = 0,
    barriers: u64 = 0,
    discarded: u64 = 0,
    failures: u64 = 0,
    peak_slots: u64 = 0,
    const fields = .{ "frames", "misses", "hits", "stores", "batches", "published", "barriers", "discarded", "failures", "peak_slots" };
    pub fn merge(dst: *Stats, src: *const Stats) void {
        inline for (fields) |name| {
            const n = @field(src, name);
            if (n != 0) _ = @atomicRmw(u64, &@field(dst, name), if (comptime std.mem.eql(u8, name, "peak_slots")) .Max else .Add, n, .monotonic);
        }
    }
    pub fn read(src: *const Stats, dest: *Stats) void {
        dest.* = .{};
        inline for (fields) |name| @field(dest, name) = @atomicLoad(u64, &@field(src, name), .monotonic);
    }
};

fn classify(orig: u256, cur: u256, next: u256) c_int {
    if (cur == next) return 0;
    if (orig == cur) {
        if (orig == 0) return 1;
        if (next == 0) return 2;
        return 3;
    }
    if (orig == next) {
        if (orig == 0) return 7;
        if (cur == 0) return 6;
        return 8;
    }
    if (cur == 0) return 4;
    if (next == 0) return 5;
    return 0;
}

inline fn readUnaligned(comptime T: type, ptr: *const [@sizeOf(T)]u8) T {
    var val: T = undefined;
    @memcpy(std.mem.asBytes(&val), ptr);
    return val;
}

inline fn writeUnaligned(comptime T: type, dst: *[@sizeOf(T)]u8, val: T) void {
    @memcpy(dst, std.mem.asBytes(&val));
}

inline fn writeU256Be(dst: *[32]u8, val: u256) void {
    if (comptime builtin.cpu.arch.endian() == .little) {
        const limbs: [4]u64 = @bitCast(val);
        writeUnaligned(u64, dst[0..8], @byteSwap(limbs[3]));
        writeUnaligned(u64, dst[8..16], @byteSwap(limbs[2]));
        writeUnaligned(u64, dst[16..24], @byteSwap(limbs[1]));
        writeUnaligned(u64, dst[24..32], @byteSwap(limbs[0]));
    } else {
        std.mem.writeInt(u256, dst, val, .big);
    }
}

inline fn readU256Be(src: *const [32]u8) u256 {
    if (comptime builtin.cpu.arch.endian() == .little) {
        const limbs: [4]u64 = .{
            @byteSwap(readUnaligned(u64, src[24..32])),
            @byteSwap(readUnaligned(u64, src[16..24])),
            @byteSwap(readUnaligned(u64, src[8..16])),
            @byteSwap(readUnaligned(u64, src[0..8])),
        };
        return @bitCast(limbs);
    } else {
        return std.mem.readInt(u256, src, .big);
    }
}

inline fn eqlAddr(a: *const [20]u8, b: *const [20]u8) bool {
    const a0 = readUnaligned(u64, a[0..8]);
    const b0 = readUnaligned(u64, b[0..8]);
    const a1 = readUnaligned(u64, a[8..16]);
    const b1 = readUnaligned(u64, b[8..16]);
    const a2 = readUnaligned(u32, a[16..20]);
    const b2 = readUnaligned(u32, b[16..20]);
    return ((a0 ^ b0) | (a1 ^ b1) | (a2 ^ b2)) == 0;
}

// The index is just a candidate selector. Every lookup also compares the
// whole key and, when there is more than one owner, the entire address.
inline fn hashKey(key: u256) u64 {
    return std.hash.Wyhash.hash(0, std.mem.asBytes(&key));
}

inline fn hashKeyAddr(addr: *const [20]u8, key: u256) u64 {
    return std.hash.Wyhash.hash(hashKey(key), addr);
}

const Entry = struct {
    key: u256,
    current: u256,
    initial: u256,
    original: u256,
};

const Err = error{ OutOfMemory, DatabaseCorrupted };

// Small inline capacity keeps Segment compact (all-zero defaults -> fast bzero)
// while eliminating heap allocations for 1..4 slot segments.
const inline_cap: u32 = 4;
const initial_heap_cap: u32 = 64;

// Single-slab overflow storage owned strictly by one Segment.
// Layout in 16-byte aligned allocation:
//   [0 .. header_size)           Heap header
//   [header_size .. table_off)   [heap_cap]Entry (128B each, align 16)
//   [table_off .. dw_off)        [2 * heap_cap]u64 open-addressing index table (tag32 | (idx + 1))
//   [dw_off .. alloc_bytes)      [dirty_words_cap]u64 dirty bitset for slot indices >= 64
const Heap = struct {
    alloc_bytes: usize align(16),
    heap_cap: u32,
    // After a barrier only a prefix of a large retained table needs clearing.
    // active_cap limits insertions until that prefix expands to the full slab.
    active_cap: u32,
    hash_mask: u32,
    dirty_min_word: u32,
    dirty_max_word: u32,
    addrs_cap: u32,
    addrs_ptr: ?[*][20]u8,
    hash_active: bool,

    const header_size: usize = std.mem.alignForward(usize, @sizeOf(Heap), @alignOf(Entry));

    fn dirtyWordsNeeded(heap_cap: u32) u32 {
        const total: u64 = @as(u64, inline_cap) + @as(u64, heap_cap);
        if (total <= 64) return 0;
        return @intCast(((total - 64) + 63) >> 6);
    }

    fn slabBytes(heap_cap: u32) Err!usize {
        const hash_cap: u32 = std.math.mul(u32, heap_cap, 2) catch return error.OutOfMemory;
        const entries_bytes = std.math.mul(usize, @as(usize, heap_cap), @sizeOf(Entry)) catch return error.OutOfMemory;
        const table_bytes = std.math.mul(usize, @as(usize, hash_cap), @sizeOf(u64)) catch return error.OutOfMemory;
        const dw_bytes = std.math.mul(usize, @as(usize, dirtyWordsNeeded(heap_cap)), @sizeOf(u64)) catch return error.OutOfMemory;
        const a1 = std.math.add(usize, header_size, entries_bytes) catch return error.OutOfMemory;
        const a2 = std.math.add(usize, a1, table_bytes) catch return error.OutOfMemory;
        return std.math.add(usize, a2, dw_bytes) catch return error.OutOfMemory;
    }

    fn allocSlab(a: std.mem.Allocator, heap_cap: u32) Err!*Heap {
        const bytes = try slabBytes(heap_cap);
        const mem = try a.alignedAlloc(u8, .@"16", bytes);
        const h: *Heap = @ptrCast(mem.ptr);
        const hash_cap = heap_cap * 2;
        const dw_cap = dirtyWordsNeeded(heap_cap);
        h.* = .{
            .alloc_bytes = bytes,
            .heap_cap = heap_cap,
            .active_cap = heap_cap,
            .hash_mask = hash_cap - 1,
            .dirty_min_word = std.math.maxInt(u32),
            .dirty_max_word = 0,
            .addrs_cap = 0,
            .addrs_ptr = null,
            .hash_active = false,
        };
        if (dw_cap != 0) @memset(h.dirtyWords()[0..dw_cap], 0);
        return h;
    }

    inline fn basePtr(h: *Heap) [*]align(16) u8 {
        return @ptrCast(h);
    }

    inline fn entries(h: *Heap) [*]Entry {
        return @ptrCast(@alignCast(h.basePtr() + header_size));
    }

    inline fn table(h: *Heap) [*]u64 {
        const off = header_size + @as(usize, h.heap_cap) * @sizeOf(Entry);
        return @ptrCast(@alignCast(h.basePtr() + off));
    }

    inline fn tableSlice(h: *Heap) []u64 {
        return h.table()[0 .. @as(usize, h.hash_mask) + 1];
    }

    inline fn dirtyWords(h: *Heap) [*]u64 {
        // Dirty words always follow the entire allocated table.
        const hash_cap = @as(usize, h.heap_cap) * 2;
        const off = header_size + @as(usize, h.heap_cap) * @sizeOf(Entry) + hash_cap * @sizeOf(u64);
        return @ptrCast(@alignCast(h.basePtr() + off));
    }

    fn ensureAddrs(h: *Heap, a: std.mem.Allocator, needed: u32) Err!void {
        if (h.addrs_cap >= needed) return;
        var new_cap: u32 = if (h.addrs_cap == 0) 16 else h.addrs_cap;
        while (new_cap < needed) {
            new_cap = std.math.mul(u32, new_cap, 2) catch return error.OutOfMemory;
        }
        const new_buf = try a.alloc([20]u8, new_cap);
        if (h.addrs_ptr) |old| {
            @memcpy(new_buf[0..h.addrs_cap], old[0..h.addrs_cap]);
            a.free(old[0..h.addrs_cap]);
        }
        h.addrs_ptr = new_buf.ptr;
        h.addrs_cap = new_cap;
    }

    fn resetForBarrier(h: *Heap) void {
        h.hash_active = false;
        h.active_cap = @min(h.heap_cap, 256);
        h.hash_mask = h.active_cap * 2 - 1;
        if (h.dirty_min_word <= h.dirty_max_word) {
            @memset(h.dirtyWords()[h.dirty_min_word .. h.dirty_max_word + 1], 0);
            h.dirty_min_word = std.math.maxInt(u32);
            h.dirty_max_word = 0;
        }
    }

    noinline fn destroy(h: *Heap, a: std.mem.Allocator) void {
        if (h.addrs_ptr) |p| a.free(p[0..h.addrs_cap]);
        a.free(h.basePtr()[0..h.alloc_bytes]);
    }

    inline fn insertRaw(h: *Heap, hash: u64, idx: u32) void {
        const mask: usize = h.hash_mask;
        const tbl = h.table();
        const cell: u64 = (hash & 0xffff_ffff_0000_0000) | (@as(u64, idx) + 1);
        var pos: usize = @as(usize, @truncate(hash)) & mask;
        while (tbl[pos] != 0) {
            pos = (pos + 1) & mask;
        }
        tbl[pos] = cell;
    }
};

pub const Segment = struct {
    config: ?Config = null,
    stats: Stats = .{},
    dirty: usize = 0,
    dirty_inline: u64 = 0,
    spill: ?*Heap = null,
    len: u32 = 0,
    last_plus_one: u32 = 0,
    multi_addr: bool = false,
    first_addr: [20]u8 = undefined,
    inline_entries: [inline_cap]Entry = undefined,

    pub fn deinit(s: *Segment, a: std.mem.Allocator) void {
        if (s.spill) |h| h.destroy(a);
    }

    inline fn entryPtr(s: *Segment, idx: u32) *Entry {
        if (idx < inline_cap) return &s.inline_entries[idx];
        return &s.spill.?.entries()[idx - inline_cap];
    }

    inline fn addrPtr(s: *const Segment, idx: u32) *const [20]u8 {
        if (!s.multi_addr) return &s.first_addr;
        return &s.spill.?.addrs_ptr.?[idx];
    }

    inline fn loadInto(s: *const Segment, ctx: Ctx, address: *const [20]u8, key: u256, dst: *Entry) Err!bool {
        var word: [32]u8 = undefined;
        writeU256Be(&word, key);
        var orig: [32]u8 = undefined;
        var cur: [32]u8 = undefined;
        const warm = s.config.?.load(ctx, address, &word, &orig, &cur);
        if (warm != 0 and warm != 1) return error.DatabaseCorrupted;
        const value = readU256Be(&cur);
        dst.* = .{
            .key = key,
            .current = value,
            .initial = value,
            .original = readU256Be(&orig),
        };
        return warm == 0;
    }

    noinline fn ensureSpillCapacity(s: *Segment, a: std.mem.Allocator, needed_len: u32, need_addrs: bool) Err!*Heap {
        if (s.spill == null) {
            var cap = initial_heap_cap;
            while (@as(u64, inline_cap) + @as(u64, cap) < needed_len) {
                cap = std.math.mul(u32, cap, 4) catch (std.math.mul(u32, cap, 2) catch return error.OutOfMemory);
            }
            const h = try Heap.allocSlab(a, cap);
            if (need_addrs) {
                h.ensureAddrs(a, needed_len) catch |err| {
                    h.destroy(a);
                    return err;
                };
            }
            s.spill = h;
            return h;
        }
        var h = s.spill.?;
        const total_cap: u64 = @as(u64, inline_cap) + @as(u64, h.heap_cap);
        if (needed_len > total_cap) {
            var new_cap = h.heap_cap;
            while (@as(u64, inline_cap) + @as(u64, new_cap) < needed_len) {
                new_cap = std.math.mul(u32, new_cap, 4) catch (std.math.mul(u32, new_cap, 2) catch return error.OutOfMemory);
            }
            const new_h = try Heap.allocSlab(a, new_cap);
            const heap_len: usize = if (s.len > inline_cap) s.len - inline_cap else 0;
            if (heap_len != 0) {
                @memcpy(new_h.entries()[0..heap_len], h.entries()[0..heap_len]);
            }
            if (h.dirty_min_word <= h.dirty_max_word) {
                const start_w = h.dirty_min_word;
                const end_w = h.dirty_max_word + 1;
                @memcpy(new_h.dirtyWords()[start_w..end_w], h.dirtyWords()[start_w..end_w]);
                new_h.dirty_min_word = h.dirty_min_word;
                new_h.dirty_max_word = h.dirty_max_word;
            }
            new_h.addrs_ptr = h.addrs_ptr;
            new_h.addrs_cap = h.addrs_cap;
            if (need_addrs and new_h.addrs_cap < needed_len) {
                new_h.ensureAddrs(a, needed_len) catch |err| {
                    h.addrs_ptr = new_h.addrs_ptr;
                    h.addrs_cap = new_h.addrs_cap;
                    new_h.addrs_ptr = null;
                    new_h.addrs_cap = 0;
                    new_h.destroy(a);
                    return err;
                };
            }
            h.addrs_ptr = null;
            h.addrs_cap = 0;
            if (h.hash_active) {
                @memset(new_h.tableSlice(), 0);
                new_h.hash_active = true;
                s.rebuildHashInto(new_h, s.multi_addr);
            }
            h.destroy(a);
            s.spill = new_h;
            h = new_h;
        } else {
            if (need_addrs) try h.ensureAddrs(a, needed_len);
            if (needed_len > @as(u64, inline_cap) + h.active_cap) {
                h.active_cap = h.heap_cap;
                h.hash_mask = h.active_cap * 2 - 1;
                if (h.hash_active) s.activateHash(h, s.multi_addr);
            }
        }
        return h;
    }

    fn rebuildHashInto(s: *Segment, h: *Heap, use_addr: bool) void {
        var i: u32 = 0;
        while (i < s.len) : (i += 1) {
            const k = if (i < inline_cap) s.inline_entries[i].key else h.entries()[i - inline_cap].key;
            const hash = if (use_addr) hashKeyAddr(&h.addrs_ptr.?[i], k) else hashKey(k);
            h.insertRaw(hash, i);
        }
    }

    fn activateHash(s: *Segment, h: *Heap, use_addr: bool) void {
        @memset(h.tableSlice(), 0);
        s.rebuildHashInto(h, use_addr);
        h.hash_active = true;
    }

    noinline fn insertInlineMiss(s: *Segment, ctx: Ctx, address: *const [20]u8, key: u256) Err!bool {
        const cur_len = s.len;
        const cold = try s.loadInto(ctx, address, key, &s.inline_entries[cur_len]);
        if (cur_len == 0) s.first_addr = address.*;
        const next_len = cur_len + 1;
        s.len = next_len;
        s.last_plus_one = next_len;
        s.stats.misses += 1;
        s.stats.peak_slots = @max(s.stats.peak_slots, @as(u64, next_len));
        return cold;
    }

    noinline fn insertSpilledSingle(s: *Segment, a: std.mem.Allocator, ctx: Ctx, address: *const [20]u8, key: u256, hash: u64, pos: usize) Err!bool {
        const i = s.len;
        if (i >= std.math.maxInt(u32)) return error.OutOfMemory;
        var h = s.spill.?;
        const grew = @as(u64, i) >= @as(u64, inline_cap) + @as(u64, h.active_cap);
        if (grew) {
            h = try s.ensureSpillCapacity(a, i + 1, false);
        }
        const cold = try s.loadInto(ctx, address, key, &h.entries()[i - inline_cap]);
        if (grew) {
            h.insertRaw(hash, i);
        } else {
            h.table()[pos] = (hash & 0xffff_ffff_0000_0000) | (@as(u64, i) + 1);
        }
        s.len = i + 1;
        s.last_plus_one = i + 1;
        s.stats.misses += 1;
        s.stats.peak_slots = @max(s.stats.peak_slots, @as(u64, i) + 1);
        return cold;
    }

    noinline fn accessSpilledSingle(s: *Segment, a: std.mem.Allocator, ctx: Ctx, address: *const [20]u8, key: u256) Err!bool {
        const h = s.spill.?;
        const hash = hashKey(key);
        const want_tag: u64 = hash & 0xffff_ffff_0000_0000;
        const mask: usize = h.hash_mask;
        const tbl = h.table();
        var pos: usize = @as(usize, @truncate(hash)) & mask;
        while (true) {
            const cell = tbl[pos];
            if (cell == 0) break;
            if ((cell & 0xffff_ffff_0000_0000) == want_tag) {
                const idx: u32 = @truncate(cell - 1);
                if (s.entryPtr(idx).key == key) {
                    s.last_plus_one = idx + 1;
                    s.stats.hits += 1;
                    return false;
                }
            }
            pos = (pos + 1) & mask;
        }
        return s.insertSpilledSingle(a, ctx, address, key, hash, pos);
    }

    noinline fn spillFromInlineSingle(s: *Segment, a: std.mem.Allocator, ctx: Ctx, address: *const [20]u8, key: u256) Err!bool {
        const i = s.len;
        const h = try s.ensureSpillCapacity(a, i + 1, false);
        const cold = try s.loadInto(ctx, address, key, &h.entries()[0]);
        s.activateHash(h, false);
        h.insertRaw(hashKey(key), i);
        s.len = i + 1;
        s.last_plus_one = i + 1;
        s.stats.misses += 1;
        s.stats.peak_slots = @max(s.stats.peak_slots, @as(u64, i) + 1);
        return cold;
    }

    noinline fn accessMultiAddr(s: *Segment, a: std.mem.Allocator, ctx: Ctx, address: *const [20]u8, key: u256) Err!bool {
        if (s.multi_addr) {
            const h_cur = s.spill.?;
            const addrs = h_cur.addrs_ptr.?;
            if (s.last_plus_one != 0) {
                const last_idx = s.last_plus_one - 1;
                if (s.entryPtr(last_idx).key == key and eqlAddr(&addrs[last_idx], address)) {
                    s.stats.hits += 1;
                    return false;
                }
            }
            if (!h_cur.hash_active) {
                var j: u32 = 0;
                while (j < s.len) : (j += 1) {
                    if (s.inline_entries[j].key == key and eqlAddr(&addrs[j], address)) {
                        s.last_plus_one = j + 1;
                        s.stats.hits += 1;
                        return false;
                    }
                }
            } else {
                const hash = hashKeyAddr(address, key);
                const want_tag: u64 = hash & 0xffff_ffff_0000_0000;
                const mask: usize = h_cur.hash_mask;
                const tbl = h_cur.table();
                var pos: usize = @as(usize, @truncate(hash)) & mask;
                while (true) {
                    const cell = tbl[pos];
                    if (cell == 0) break;
                    if ((cell & 0xffff_ffff_0000_0000) == want_tag) {
                        const idx: u32 = @truncate(cell - 1);
                        if (s.entryPtr(idx).key == key and eqlAddr(&addrs[idx], address)) {
                            s.last_plus_one = idx + 1;
                            s.stats.hits += 1;
                            return false;
                        }
                    }
                    pos = (pos + 1) & mask;
                }
            }
        }
        const i = s.len;
        if (i >= std.math.maxInt(u32)) return error.OutOfMemory;
        const h = try s.ensureSpillCapacity(a, i + 1, true);
        const dst: *Entry = if (i < inline_cap) &s.inline_entries[i] else &h.entries()[i - inline_cap];
        const cold = try s.loadInto(ctx, address, key, dst);
        const addrs = h.addrs_ptr.?;
        const was_single = !s.multi_addr;
        if (was_single) {
            var j: u32 = 0;
            while (j < i) : (j += 1) addrs[j] = s.first_addr;
            s.multi_addr = true;
        }
        addrs[i] = address.*;
        if (i >= inline_cap) {
            if (!h.hash_active) {
                s.activateHash(h, true);
                h.insertRaw(hashKeyAddr(address, key), i);
            } else if (was_single) {
                @memset(h.tableSlice(), 0);
                s.rebuildHashInto(h, true);
                h.insertRaw(hashKeyAddr(address, key), i);
            } else {
                h.insertRaw(hashKeyAddr(address, key), i);
            }
        }
        s.len = i + 1;
        s.last_plus_one = i + 1;
        s.stats.misses += 1;
        s.stats.peak_slots = @max(s.stats.peak_slots, @as(u64, i) + 1);
        return cold;
    }

    // Called once by the canonical SLOAD or SSTORE gas handler. Pair its
    // immediately following load or store with the exact same key.
    pub fn access(s: *Segment, a: std.mem.Allocator, ctx: Ctx, address: [20]u8, key: u256) Err!bool {
        const cur_len = s.len;
        if (cur_len == 0) {
            return s.insertInlineMiss(ctx, &address, key);
        }
        if (s.multi_addr or !eqlAddr(&s.first_addr, &address)) {
            @branchHint(.cold);
            return s.accessMultiAddr(a, ctx, &address, key);
        }
        const l = s.last_plus_one;
        if (l != 0) {
            const last_idx = l - 1;
            if (s.entryPtr(last_idx).key == key) {
                s.stats.hits += 1;
                return false;
            }
            if (cur_len == 1) {
                return s.insertInlineMiss(ctx, &address, key);
            }
            if (cur_len == 2) {
                const other_idx = last_idx ^ 1;
                if (s.inline_entries[other_idx].key == key) {
                    s.last_plus_one = other_idx + 1;
                    s.stats.hits += 1;
                    return false;
                }
                return s.insertInlineMiss(ctx, &address, key);
            }
        }
        if (cur_len > inline_cap) {
            return s.accessSpilledSingle(a, ctx, &address, key);
        }
        var j: u32 = 0;
        while (j < cur_len) : (j += 1) {
            if (s.inline_entries[j].key == key) {
                s.last_plus_one = j + 1;
                s.stats.hits += 1;
                return false;
            }
        }
        if (cur_len == inline_cap) {
            return s.spillFromInlineSingle(a, ctx, &address, key);
        }
        return s.insertInlineMiss(ctx, &address, key);
    }

    pub fn find(s: *Segment, address: [20]u8, key: u256) Err!*Entry {
        const l = s.last_plus_one;
        if (l == 0) return error.DatabaseCorrupted;
        const i = l - 1;
        const e = s.entryPtr(i);
        if (e.key != key or !eqlAddr(s.addrPtr(i), &address)) return error.DatabaseCorrupted;
        return e;
    }

    inline fn setDirtyBit(s: *Segment, idx: u32) void {
        if (idx < 64) {
            s.dirty_inline |= (@as(u64, 1) << @intCast(idx));
        } else {
            const h = s.spill.?;
            const rel = idx - 64;
            const w = rel >> 6;
            h.dirtyWords()[w] |= (@as(u64, 1) << @intCast(rel & 63));
            if (w < h.dirty_min_word) h.dirty_min_word = w;
            if (w > h.dirty_max_word) h.dirty_max_word = w;
        }
    }

    inline fn clearDirtyBit(s: *Segment, idx: u32) void {
        if (idx < 64) {
            s.dirty_inline &= ~(@as(u64, 1) << @intCast(idx));
        } else {
            const h = s.spill.?;
            const rel = idx - 64;
            h.dirtyWords()[rel >> 6] &= ~(@as(u64, 1) << @intCast(rel & 63));
        }
    }

    pub fn store(s: *Segment, address: [20]u8, key: u256, next: u256) Err!c_int {
        const l = s.last_plus_one;
        if (l == 0) return error.DatabaseCorrupted;
        const idx = l - 1;
        const e = s.entryPtr(idx);
        if (e.key != key or !eqlAddr(s.addrPtr(idx), &address)) return error.DatabaseCorrupted;
        const cur = e.current;
        if (cur == next) {
            s.stats.stores += 1;
            return 0;
        }
        const status = classify(e.original, cur, next);
        const init_val = e.initial;
        if (init_val == cur) {
            if (next != init_val) {
                s.dirty += 1;
                s.setDirtyBit(idx);
            }
        } else if (next == init_val) {
            s.dirty -= 1;
            s.clearDirtyBit(idx);
        }
        e.current = next;
        s.stats.stores += 1;
        return status;
    }

    fn send(s: *Segment, ctx: Ctx, owner: *const [20]u8, data: [*]const u8, n: usize) Err!void {
        if (s.config.?.apply.?(ctx, owner, data, n) != 1) return error.DatabaseCorrupted;
        s.stats.batches += 1;
        s.stats.published += n;
        s.dirty -= n;
    }

    inline fn writeRecord(dst: *[96]u8, e: *const Entry) void {
        writeU256Be(dst[0..32], e.key);
        writeU256Be(dst[32..64], e.initial);
        writeU256Be(dst[64..96], e.current);
    }

    noinline fn publishSingle(s: *Segment, ctx: Ctx, apply_fn: Apply) Err!void {
        var buf: [96]u8 = undefined;
        const idx: u32 = @intCast(@ctz(s.dirty_inline));
        writeRecord(&buf, s.entryPtr(idx));
        if (apply_fn(ctx, &s.first_addr, &buf, 1) != 1) return error.DatabaseCorrupted;
        s.stats.batches += 1;
        s.stats.published += 1;
        s.dirty -= 1;
        if (s.dirty != 0) return error.DatabaseCorrupted;
    }

    noinline fn publishSmall(s: *Segment, ctx: Ctx, apply_fn: Apply) Err!void {
        var buf: [16 * 96]u8 = undefined;
        var mask = s.dirty_inline;
        var n: usize = 0;
        while (mask != 0) {
            const idx: u32 = @intCast(@ctz(mask));
            mask &= mask - 1;
            writeRecord(buf[n * 96 ..][0..96], s.entryPtr(idx));
            n += 1;
        }
        if (n != 0) {
            if (apply_fn(ctx, &s.first_addr, &buf, n) != 1) return error.DatabaseCorrupted;
            s.stats.batches += 1;
            s.stats.published += n;
            s.dirty -= n;
        }
        if (s.dirty != 0) return error.DatabaseCorrupted;
    }

    const BatchEmitter = struct {
        buf: [64 * 96]u8 = undefined,
        owner: [20]u8 = undefined,
        n: usize = 0,

        inline fn emit(self: *BatchEmitter, s: *Segment, ctx: Ctx, host: *const t.EvmcHostInterface, e: *const Entry, ap: *const [20]u8) Err!void {
            if (s.config.?.apply == null) {
                const addr: t.EvmcAddress = .{ .bytes = ap.* };
                var k: t.EvmcBytes32 = undefined;
                var v: t.EvmcBytes32 = undefined;
                writeU256Be(&k.bytes, e.key);
                writeU256Be(&v.bytes, e.current);
                const actual = host.set_storage(ctx, &addr, &k, &v);
                if (@backingInt(actual) != classify(e.original, e.initial, e.current)) return error.DatabaseCorrupted;
                s.stats.published += 1;
                s.dirty -= 1;
                return;
            }
            if (self.n != 0 and (self.n == 64 or (s.multi_addr and !eqlAddr(&self.owner, ap)))) {
                try s.send(ctx, &self.owner, &self.buf, self.n);
                self.n = 0;
            }
            if (self.n == 0) self.owner = ap.*;
            writeRecord(self.buf[self.n * 96 ..][0..96], e);
            self.n += 1;
        }
    };

    noinline fn publishGeneral(s: *Segment, ctx: Ctx, host: *const t.EvmcHostInterface) Err!void {
        var emitter: BatchEmitter = .{};

        var mask = s.dirty_inline;
        while (mask != 0) {
            const idx: u32 = @intCast(@ctz(mask));
            mask &= mask - 1;
            try emitter.emit(s, ctx, host, s.entryPtr(idx), s.addrPtr(idx));
        }

        if (s.spill) |h| {
            if (h.dirty_min_word <= h.dirty_max_word) {
                const dw = h.dirtyWords();
                var w = h.dirty_min_word;
                const end_w = h.dirty_max_word;
                while (w <= end_w) : (w += 1) {
                    var word = dw[w];
                    while (word != 0) {
                        const bit: u32 = @intCast(@ctz(word));
                        word &= word - 1;
                        const idx: u32 = 64 + (w << 6) + bit;
                        try emitter.emit(s, ctx, host, &h.entries()[idx - inline_cap], s.addrPtr(idx));
                    }
                }
            }
        }

        if (emitter.n != 0) try s.send(ctx, &emitter.owner, &emitter.buf, emitter.n);
        if (s.dirty != 0) return error.DatabaseCorrupted;
    }

    inline fn publish(s: *Segment, ctx: Ctx, host: *const t.EvmcHostInterface) Err!void {
        if (s.config.?.apply) |apply_fn| {
            const has_heap_dirty = if (s.spill) |h| h.dirty_min_word <= h.dirty_max_word else false;
            if (!s.multi_addr and !has_heap_dirty) {
                if (s.dirty == 1 and s.dirty_inline != 0) return s.publishSingle(ctx, apply_fn);
                if (s.dirty <= 16) return s.publishSmall(ctx, apply_fn);
            }
        }
        return s.publishGeneral(ctx, host);
    }

    pub fn flush(s: *Segment, ctx: Ctx, host: *const t.EvmcHostInterface, barrier: bool) Err!void {
        if (s.dirty != 0) try s.publish(ctx, host);
        if (barrier) s.stats.barriers += 1;
        // Both a call barrier and a successful frame end close this segment.
        // Keep allocation capacity, but never reuse an index or dirty bit.
        s.last_plus_one = 0;
        if (s.len != 0) {
            s.len = 0;
            s.dirty_inline = 0;
            s.multi_addr = false;
            if (s.spill) |h| h.resetForBarrier();
        }
    }
};

const TestSink = struct {
    count: usize = 0,
    batches: usize = 0,
    previous: ?u256 = null,
    ordered: bool = true,

    fn load(_: Ctx, _: *const [20]u8, _: *const [32]u8, original: *[32]u8, current: *[32]u8) callconv(.c) c_int {
        original.* = @splat(0);
        current.* = @splat(0);
        return 0;
    }

    fn apply(ctx: Ctx, owner: *const [20]u8, bytes: [*]const u8, count: usize) callconv(.c) c_int {
        const sink: *TestSink = @ptrCast(@alignCast(ctx.?));
        if (count == 0 or count > 64) return 0;
        sink.batches += 1;
        for (0..count) |i| {
            const record = bytes[i * 96 ..][0..96];
            const key = std.mem.readInt(u256, record[0..32], .big);
            const expected = std.mem.readInt(u256, record[32..64], .big);
            const next = std.mem.readInt(u256, record[64..96], .big);
            if (expected != 0 or next != key + 1 or owner[19] != @as(u8, @intFromBool(key >= 69))) return 0;
            if (sink.previous) |prev| if (prev >= key) {
                sink.ordered = false;
            };
            sink.previous = key;
            sink.count += 1;
        }
        return 1;
    }
};

test "four inline slots need no heap, even across a restored write and a barrier" {
    var empty: [0]u8 = .{};
    var fixed = std.heap.FixedBufferAllocator.init(&empty);
    var seg: Segment = .{ .config = .{ .load = TestSink.load, .apply = TestSink.apply } };
    defer seg.deinit(fixed.allocator());
    var sink: TestSink = .{};
    const ctx: Ctx = @ptrCast(&sink);
    const host: t.EvmcHostInterface = undefined; // Batched mode only uses the supplied callbacks.
    const owner: [20]u8 = @splat(0);
    for (0..4) |i| {
        try std.testing.expect(try seg.access(fixed.allocator(), ctx, owner, i));
        _ = try seg.store(owner, i, i + 1);
    }
    try std.testing.expect(!try seg.access(fixed.allocator(), ctx, owner, 2));
    _ = try seg.store(owner, 2, 0);
    try seg.flush(ctx, &host, true);
    try std.testing.expect(sink.ordered and sink.count == 3 and sink.batches == 1);
    try std.testing.expectError(error.DatabaseCorrupted, seg.find(owner, 2));
    try std.testing.expect(try seg.access(fixed.allocator(), ctx, owner, 2));
    try seg.flush(ctx, &host, false);
    try std.testing.expectEqual(@as(usize, 3), sink.count);
}

test "dirty slot publication preserves order after growth, owner changes and repeated barriers" {
    const a = std.testing.allocator;
    var seg: Segment = .{ .config = .{ .load = TestSink.load, .apply = TestSink.apply } };
    defer seg.deinit(a);
    const host: t.EvmcHostInterface = undefined;
    for ([_]usize{ 260, 5, 65, 4, 1100, 1 }) |len| {
        var sink: TestSink = .{};
        const ctx: Ctx = @ptrCast(&sink);
        for (0..len) |i| {
            var owner: [20]u8 = @splat(0);
            owner[19] = @intFromBool(i >= 69);
            try std.testing.expect(try seg.access(a, ctx, owner, i));
        }
        // Dirty in reverse order, then restore the two slots flanking the first bitset boundary.
        var count: usize = 0;
        for (0..len) |k| {
            const i = len - k - 1;
            var owner: [20]u8 = @splat(0);
            owner[19] = @intFromBool(i >= 69);
            try std.testing.expect(!try seg.access(a, ctx, owner, i));
            _ = try seg.store(owner, i, i + 1);
            if (i == 63 or i == 64) {
                _ = try seg.store(owner, i, 0);
            } else count += 1;
        }
        try seg.flush(ctx, &host, true);
        try std.testing.expect(sink.ordered);
        try std.testing.expectEqual(count, sink.count);
    }
}

test "retained spill expands its index without moving dirty bits or losing earlier owners" {
    const a = std.testing.allocator;
    var seg: Segment = .{ .config = .{ .load = TestSink.load, .apply = TestSink.apply } };
    defer seg.deinit(a);
    const host: t.EvmcHostInterface = undefined;
    const owner: [20]u8 = @splat(0);
    for (0..1024) |i| try std.testing.expect(try seg.access(a, null, owner, i));
    try seg.flush(null, &host, true);
    const heap = seg.spill.?;
    for ([_]bool{ false, true }) |mixed| {
        var sink: TestSink = .{};
        const ctx: Ctx = @ptrCast(&sink);
        try std.testing.expect(heap.active_cap < heap.heap_cap);
        for (0..300) |i| {
            var addr = owner;
            addr[19] = @intFromBool(mixed and i >= 69);
            try std.testing.expect(try seg.access(a, ctx, addr, i));
            if (i == 64 or (mixed and i == 260)) _ = try seg.store(addr, i, i + 1);
        }
        try std.testing.expectEqual(heap, seg.spill.?);
        try std.testing.expectEqual(heap.heap_cap, heap.active_cap);
        for (0..300) |i| {
            var addr = owner;
            addr[19] = @intFromBool(mixed and i >= 69);
            try std.testing.expect(!try seg.access(a, ctx, addr, i));
        }
        try seg.flush(ctx, &host, true);
        try std.testing.expect(sink.ordered);
        try std.testing.expectEqual(@as(usize, if (mixed) 2 else 1), sink.count);
    }
}
