// Immutable witness owners. Only enabled by the opt-in Rust driver.
// The constructor gives the engine its own strong reference to immutable
// Bytes. No allocation can be recycled while its entry is reachable.
const std = @import("std");
const Self = @This();
pub const Release = *const fn (*anyopaque) callconv(.c) void;
const Entry = struct { code: []const u8, digest: [32]u8, owner: *anyopaque, release: Release };

const capacity = 1024;
const slots = 2048;
const probes = 8;
const budget = 8 * 1024 * 1024;
stored: [capacity]Entry,
index: [slots]u16,
count: u16,
used: usize,

pub fn reset(self: *Self) void {
    @memset(&self.index, 0);
    self.count = 0;
    self.used = 0;
}

// Detach the scope from TLS before releasing any owner.
pub fn deinit(self: *Self) void {
    for (self.stored[0..self.count]) |entry| entry.release(entry.owner);
    self.reset();
}

fn slot(code: []const u8) usize {
    const ptr: usize = @intFromPtr(code.ptr);
    return std.hash.Wyhash.hash(code.len, std.mem.asBytes(&ptr)) & (slots - 1);
}

// A successful retain transfers ownership. Otherwise the caller drops its
// reference and the standard VM digest cache handles later executions.
pub fn retain(self: *Self, code: []const u8, digest: [32]u8, owner: *anyopaque, release: Release) bool {
    if (code.len == 0 or code.len > 24576 or self.count == capacity or code.len > budget - self.used) return false;
    const first = slot(code);
    for (0..probes) |i| {
        const p = &self.index[(first + i) & (slots - 1)];
        if (p.* != 0) continue;
        self.stored[self.count] = .{ .code = code, .digest = digest, .owner = owner, .release = release };
        self.count += 1;
        p.* = self.count;
        self.used += code.len;
        return true;
    }
    return false;
}

pub fn find(self: *const Self, code: []const u8) ?[32]u8 {
    if (code.len == 0 or code.len > 24576) return null;
    const first = slot(code);
    for (0..probes) |i| {
        const p = self.index[(first + i) & (slots - 1)];
        if (p == 0) break;
        const entry = &self.stored[p - 1];
        if (code.len == entry.code.len and code.ptr == entry.code.ptr) return entry.digest;
    }
    return null;
}

fn releaseCount(ptr: *anyopaque) callconv(.c) void {
    const value: *usize = @ptrCast(@alignCast(ptr));
    value.* += 1;
}

test "only the retained allocation at its exact logical length can match" {
    var table: Self = undefined;
    table.reset();
    var released: usize = 0;
    var code: [66]u8 = @splat(42);
    var duplicate = code;
    const digest: [32]u8 = @splat(3);
    try std.testing.expect(table.retain(code[0..33], digest, &released, releaseCount));
    try std.testing.expectEqual(digest, table.find(code[0..33]).?);
    try std.testing.expect(table.find(code[0..32]) == null);
    try std.testing.expect(table.find(code[0..34]) == null);
    try std.testing.expect(table.find(code[1..34]) == null);
    try std.testing.expect(table.find(duplicate[0..33]) == null);
    table.deinit();
    try std.testing.expectEqual(1, released);
    code[1] = 0;
    try std.testing.expect(table.find(code[0..33]) == null);
    table.deinit();
    try std.testing.expectEqual(1, released);
}

test "a rejected transfer never releases the caller's owner" {
    var table: Self = undefined;
    table.reset();
    var released: usize = 0;
    const digest: [32]u8 = @splat(5);
    try std.testing.expect(!table.retain("", digest, &released, releaseCount));
    table.count = capacity;
    try std.testing.expect(!table.retain("full", digest, &released, releaseCount));
    table.reset();
    table.used = budget - 1;
    try std.testing.expect(!table.retain("too many bytes", digest, &released, releaseCount));
    table.reset();
    for (0..probes) |_| try std.testing.expect(table.retain("duplicate", digest, &released, releaseCount));
    try std.testing.expect(!table.retain("duplicate", digest, &released, releaseCount));
    table.deinit();
    try std.testing.expectEqual(probes, released);
}
