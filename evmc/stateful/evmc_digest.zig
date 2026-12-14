// A frame's code is borrowed, address aliases are possible, and the caller can
// modify its buffer before the next call. Only full byte equality authorizes a
// hit. The selector is a hint. No account, pointer, VM state or host callback
// survives a call. Owned by Saved under the VM lock or synchronous reentry.
const std = @import("std");
const Self = @This();
const max_code = 24576;
const sets = 64;
const ways = 4;
const Set = struct {
    len: [ways]u16 = @splat(0),
    order: [ways]u8 = .{ 0, 1, 2, 3 },
    hashes: [ways][32]u8 = undefined,

    fn promote(self: *Set, pos: usize) void {
        const idx = self.order[pos];
        var n = pos;
        while (n != 0) : (n -= 1) self.order[n] = self.order[n - 1];
        self.order[0] = idx;
    }
};

meta: [sets]Set,
bytes: [sets][ways][max_code]u8,

pub fn reset(self: *Self) void {
    for (&self.meta) |*s| s.* = .{};
}

// Sample a bounded amount of data. Even deliberate collisions only affect
// eviction order, and a miss never compares more than four candidates.
fn bucket(code: []const u8) usize {
    const h = if (code.len <= 64)
        std.hash.Wyhash.hash(0, code)
    else blk: {
        const mid = code.len / 2;
        var sample: [64]u8 = undefined;
        @memcpy(sample[0..16], code[0..16]);
        @memcpy(sample[16..32], code[code.len / 4 ..][0..16]);
        @memcpy(sample[32..48], code[mid..][0..16]);
        @memcpy(sample[48..64], code[code.len - 16 ..]);
        break :blk std.hash.Wyhash.hash(code.len, &sample);
    };
    return @intCast(h % sets);
}

pub fn resolve(self: *Self, code: []const u8, comptime hash: fn ([]const u8) [32]u8) [32]u8 {
    if (code.len == 0 or code.len > max_code) return hash(code);
    const i = bucket(code);
    const s = &self.meta[i];
    for (s.order, 0..) |idx, pos| {
        if (s.len[idx] == code.len and std.mem.eql(u8, code, self.bytes[i][idx][0..code.len])) {
            s.promote(pos);
            return s.hashes[idx];
        }
    }
    const digest = hash(code);
    const victim = s.order[ways - 1];
    @memcpy(self.bytes[i][victim][0..code.len], code);
    s.hashes[victim] = digest;
    s.len[victim] = @intCast(code.len);
    s.promote(ways - 1);
    return digest;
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

test "unsampled differences in a reused buffer collide safely and evict least recent" {
    const c = try std.testing.allocator.create(Self);
    defer std.testing.allocator.destroy(c);
    c.reset();
    Probe.count = 0;
    var buf: [256]u8 = @splat(0);
    const initial = bucket(&buf);
    for ([_]u8{ 1, 2, 3, 4, 1, 5, 1, 2 }, [_]usize{ 1, 2, 3, 4, 4, 5, 5, 6 }) |v, n| {
        buf[230] = v;
        try std.testing.expectEqual(initial, bucket(&buf));
        try std.testing.expectEqual(Probe.direct(&buf), c.resolve(&buf, Probe.hash));
        try std.testing.expectEqual(n, Probe.count);
    }
    c.reset();
    _ = c.resolve(&buf, Probe.hash);
    try std.testing.expectEqual(7, Probe.count);
}

test "boundaries, oversized bypass, changing code and distinct caller addresses" {
    const c = try std.testing.allocator.create(Self);
    defer std.testing.allocator.destroy(c);
    c.reset();
    var a: [max_code + 1]u8 = @splat(0x42);
    for ([_]usize{ 0, 1, 16, 31, 63, 64, 65, 135, 136, 137, 1024, max_code, max_code + 1 }) |n| {
        Probe.count = 0;
        const other = a;
        try std.testing.expectEqual(Probe.direct(a[0..n]), c.resolve(a[0..n], Probe.hash));
        try std.testing.expectEqual(Probe.direct(other[0..n]), c.resolve(other[0..n], Probe.hash));
        try std.testing.expectEqual(@as(usize, if (n == 0 or n > max_code) 2 else 1), Probe.count);
        if (n != 0) {
            a[n - 1] ^= 1;
            try std.testing.expectEqual(Probe.direct(a[0..n]), c.resolve(a[0..n], Probe.hash));
        }
    }
}
