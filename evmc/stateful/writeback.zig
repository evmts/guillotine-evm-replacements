const std = @import("std");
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
const Key = struct { address: [20]u8, key: u256 };
const Entry = struct { id: Key, original: u256, initial: u256, current: u256 };
const Err = error{ OutOfMemory, DatabaseCorrupted };
pub const Segment = struct {
    config: ?Config = null,
    stats: Stats = .{},
    index: std.AutoHashMapUnmanaged(Key, u32) = .empty,
    entries: std.ArrayList(Entry) = .empty,
    last: ?u32 = null,
    dirty: usize = 0,

    pub fn deinit(s: *Segment, a: std.mem.Allocator) void {
        s.index.deinit(a);
        s.entries.deinit(a);
    }
    // Called once by the canonical SLOAD or SSTORE gas handler. Pair its
    // immediately following load or store with the exact same key.
    pub fn access(s: *Segment, a: std.mem.Allocator, ctx: Ctx, address: [20]u8, key: u256) Err!bool {
        const k: Key = .{ .address = address, .key = key };
        const pos = try s.index.getOrPut(a, k);
        if (pos.found_existing) {
            s.last = pos.value_ptr.*;
            s.stats.hits += 1;
            return false;
        }
        // Any error poisons the entire frame. No further access is permitted.
        var word: [32]u8 = undefined;
        std.mem.writeInt(u256, &word, key, .big);
        var orig: [32]u8 = undefined;
        var cur: [32]u8 = undefined;
        const warm = s.config.?.load(ctx, &address, &word, &orig, &cur);
        if (warm != 0 and warm != 1) return error.DatabaseCorrupted;
        const value = std.mem.readInt(u256, &cur, .big);
        const i = s.entries.items.len;
        if (i >= std.math.maxInt(u32)) return error.OutOfMemory;
        try s.entries.append(a, .{ .id = k, .original = std.mem.readInt(u256, &orig, .big), .initial = value, .current = value });
        pos.value_ptr.* = @intCast(i);
        s.last = @intCast(i);
        s.stats.misses += 1;
        s.stats.peak_slots = @max(s.stats.peak_slots, i + 1);
        return warm == 0;
    }
    pub fn find(s: *Segment, address: [20]u8, key: u256) Err!*Entry {
        const i = s.last orelse return error.DatabaseCorrupted;
        const e = &s.entries.items[i];
        if (e.id.key != key or !std.mem.eql(u8, &address, &e.id.address)) return error.DatabaseCorrupted;
        return e;
    }
    pub fn store(s: *Segment, address: [20]u8, key: u256, next: u256) Err!c_int {
        const e = try s.find(address, key);
        const status = classify(e.original, e.current, next);
        if (e.initial == e.current and next != e.initial) s.dirty += 1;
        if (e.initial != e.current and next == e.initial) s.dirty -= 1;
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
    noinline fn publish(s: *Segment, ctx: Ctx, host: *const t.EvmcHostInterface) Err!void {
        var buf: [64 * 96]u8 = undefined;
        var owner: [20]u8 = undefined;
        var n: usize = 0;
        for (s.entries.items) |*e| {
            if (e.initial == e.current) continue;
            if (s.config.?.apply == null) {
                const addr: t.EvmcAddress = .{ .bytes = e.id.address };
                var k: t.EvmcBytes32 = undefined;
                var v: t.EvmcBytes32 = undefined;
                std.mem.writeInt(u256, &k.bytes, e.id.key, .big);
                std.mem.writeInt(u256, &v.bytes, e.current, .big);
                const actual = host.set_storage(ctx, &addr, &k, &v);
                if (@backingInt(actual) != classify(e.original, e.initial, e.current)) return error.DatabaseCorrupted;
                s.stats.published += 1;
                s.dirty -= 1;
                continue;
            }
            if (n != 0 and (n == 64 or !std.mem.eql(u8, &owner, &e.id.address))) {
                try s.send(ctx, &owner, &buf, n);
                n = 0;
            }
            if (n == 0) owner = e.id.address;
            const dst = buf[n * 96 ..];
            std.mem.writeInt(u256, dst[0..32], e.id.key, .big);
            std.mem.writeInt(u256, dst[32..64], e.initial, .big);
            std.mem.writeInt(u256, dst[64..96], e.current, .big);
            n += 1;
        }
        if (n != 0) try s.send(ctx, &owner, &buf, n);
        if (s.dirty != 0) return error.DatabaseCorrupted;
    }
    pub fn flush(s: *Segment, ctx: Ctx, host: *const t.EvmcHostInterface, barrier: bool) Err!void {
        if (s.dirty != 0) try s.publish(ctx, host);
        if (barrier) {
            s.stats.barriers += 1;
            s.last = null;
            if (s.entries.items.len != 0) {
                s.index.clearRetainingCapacity();
                s.entries.clearRetainingCapacity();
            }
        }
    }
};
