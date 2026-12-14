//! Bounded free list of raw, uninitialized memory for one EVMC worker.
//! Callers hold the worker lock or re-enter synchronously on its owning
//! thread. A checked-out region is never on this list.
const std = @import("std");

pub fn Pool(comptime T: type, comptime limit: usize) type {
    return struct {
        const Self = @This();
        idle: [limit]*T = undefined,
        len: usize = 0,

        pub fn take(self: *Self, allocator: std.mem.Allocator) error{OutOfMemory}!*T {
            if (self.len == 0) return allocator.create(T);
            self.len -= 1;
            return self.idle[self.len];
        }

        pub fn put(self: *Self, allocator: std.mem.Allocator, item: *T) void {
            if (self.len == limit) return allocator.destroy(item);
            item.* = undefined;
            self.idle[self.len] = item;
            self.len += 1;
        }

        pub fn deinit(self: *Self, allocator: std.mem.Allocator) void {
            for (self.idle[0..self.len]) |item| allocator.destroy(item);
            self.len = 0;
        }
    };
}

test "nested messages cannot alias, repeated siblings reuse, overflow is freed" {
    const allocator = std.testing.allocator;
    const Item = struct { words: [64]u64 align(64) };
    var pool = Pool(Item, 2){};
    defer pool.deinit(allocator);
    const outer = try pool.take(allocator);
    outer.words[0] = 42;
    const child = try pool.take(allocator);
    try std.testing.expect(child != outer);
    pool.put(allocator, child);
    const sibling = try pool.take(allocator);
    try std.testing.expect(child == sibling);
    sibling.words[0] = 23;
    const grandchild = try pool.take(allocator);
    try std.testing.expect(grandchild != sibling and grandchild != outer);
    try std.testing.expectEqual(@as(u64, 42), outer.words[0]);
    pool.put(allocator, grandchild);
    pool.put(allocator, sibling);
    pool.put(allocator, outer);
    try std.testing.expectEqual(@as(usize, 2), pool.len);
    pool.deinit(allocator);
    try std.testing.expectError(error.OutOfMemory, pool.take(std.testing.failing_allocator));
}
