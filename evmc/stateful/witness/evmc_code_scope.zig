const std = @import("std");
const Self = @This();

// A block owns all bytes. Index collisions, capacity or allocation failure
// only forgo reuse. No witness pointer or supplied digest is trusted.
const budget = 8 * 1024 * 1024;
const entries = 1024;
const slots = 2048;
const max_probes = 4;
const Entry = struct { offset: u32, len: u32, digest: [32]u8 };
bytes: [budget]u8,
list: [entries]Entry,
index: [slots]u16,
count: u16,
used: u32,

pub fn reset(self: *Self) void {
    @memset(&self.index, 0);
    self.count = 0;
    self.used = 0;
}
fn slot(code: []const u8) usize {
    if (code.len <= 48) return std.hash.Wyhash.hash(0, code) & (slots - 1);
    const sample = code[0..16].* ++ code[code.len / 2 ..][0..16].* ++ code[code.len - 16 ..][0..16].*;
    return std.hash.Wyhash.hash(code.len, &sample) & (slots - 1);
}
pub fn prepare(self: *Self, code: []const u8, comptime hash: fn ([]const u8) [32]u8) [32]u8 {
    if (code.len == 0 or code.len > 24576 or self.count == entries or code.len > budget - self.used) return hash(code);
    const first = slot(code);
    for (0..max_probes) |i| {
        const p = &self.index[(first + i) & (slots - 1)];
        if (p.* != 0) continue;
        const dst = self.bytes[self.used..][0..code.len];
        @memcpy(dst, code);
        const digest = hash(dst);
        self.list[self.count] = .{ .offset = self.used, .len = @intCast(code.len), .digest = digest };
        self.used += @intCast(code.len);
        self.count += 1;
        p.* = self.count;
        return digest;
    }
    return hash(code);
}
pub fn find(self: *const Self, code: []const u8) ?[32]u8 {
    if (code.len == 0 or code.len > 24576) return null;
    const first = slot(code);
    for (0..max_probes) |i| {
        const p = self.index[(first + i) & (slots - 1)];
        if (p == 0) break;
        const entry = &self.list[p - 1];
        if (code.len == entry.len and std.mem.eql(u8, code, self.bytes[entry.offset..][0..code.len])) return entry.digest;
    }
    return null;
}

fn testDigest(code: []const u8) [32]u8 {
    var d: [32]u8 = undefined;
    std.crypto.hash.sha3.Keccak256.hash(code, &d, .{});
    return d;
}

test "owned bytes and equal-length inputs with the same sample" {
    const table = try std.testing.allocator.create(Self);
    defer std.testing.allocator.destroy(table);
    table.reset();
    var code: [128]u8 = @splat(0);
    const first = slot(&code);
    for (0..max_probes + 1) |i| {
        code[40] = @intCast(i);
        try std.testing.expectEqual(first, slot(&code));
        try std.testing.expect(table.find(&code) == null);
        try std.testing.expectEqual(testDigest(&code), table.prepare(&code, testDigest));
        if (i < max_probes) try std.testing.expectEqual(testDigest(&code), table.find(&code).?) else try std.testing.expect(table.find(&code) == null);
    }
    @memset(&code, 42);
    var restored: [128]u8 = @splat(0);
    for (0..max_probes) |i| {
        restored[40] = @intCast(i);
        try std.testing.expectEqual(testDigest(&restored), table.find(&restored).?);
    }
    table.reset();
    try std.testing.expect(table.find(&restored) == null);
}

test "lengths, unavailable capacity, and end of the byte pool" {
    const table = try std.testing.allocator.create(Self);
    defer std.testing.allocator.destroy(table);
    var code: [24577]u8 = @splat(1);
    table.reset();
    for ([_]usize{ 0, 24577 }) |len| {
        try std.testing.expectEqual(testDigest(code[0..len]), table.prepare(code[0..len], testDigest));
        try std.testing.expect(table.find(code[0..len]) == null);
    }
    for ([_]usize{ 1, 16, 32, 47, 48, 49, 50, 97, 24576 }) |len| {
        table.reset();
        table.used = budget - @as(u32, @intCast(len));
        try std.testing.expectEqual(testDigest(code[0..len]), table.prepare(code[0..len], testDigest));
        try std.testing.expectEqual(budget, table.used);
        try std.testing.expectEqual(testDigest(code[0..len]), table.find(code[0..len]).?);
        code[len - 1] ^= 1;
        try std.testing.expect(table.find(code[0..len]) == null);
        try std.testing.expectEqual(testDigest(code[0..len]), table.prepare(code[0..len], testDigest));
        try std.testing.expect(table.find(code[0..len]) == null);
    }
    table.reset();
    table.count = entries;
    try std.testing.expectEqual(testDigest("new"), table.prepare("new", testDigest));
    try std.testing.expect(table.find("new") == null);
}
