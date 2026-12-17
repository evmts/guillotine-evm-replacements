// Standalone code-only provider. Stock Geth can use the identical Keccak
// implementation without linking, starting, or running the replacement VM.
const k = @import("keccak_fast.zig");
threadlocal var active: bool = false;
threadlocal var count: u64 = 0;

pub export fn guillotine_evmc_witness_begin_v1(mode: c_int) callconv(.c) c_int {
    if (active or mode != 3) return 0;
    count = 0;
    active = true;
    return 1;
}
pub export fn guillotine_evmc_witness_hash_v1(data: ?[*]const u8, len: usize, out: ?*[32]u8) callconv(.c) c_int {
    if (!active or (data == null and len != 0)) return 0;
    const dest = out orelse return 0;
    const code: []const u8 = if (data) |p| p[0..len] else &.{};
    k.keccak256Bytes(code, dest);
    count += 1;
    return 1;
}
pub export fn guillotine_evmc_witness_end_v1(out: ?*[5]u64) callconv(.c) c_int {
    if (!active) return 0;
    if (out) |dest| dest.* = .{ count, 0, 0, 0, 0 };
    active = false;
    return 1;
}
