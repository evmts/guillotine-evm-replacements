/// Stateless proof verification for the shared point-evaluation experiment.
/// The client checks the versioned hash, gas and fork. All arguments are
/// fixed-width big-endian bytes. Return 1 for valid, 0 for invalid and -1
/// for an invalid ABI call or verifier failure. No blob setup is requested.
pub export fn guillotine_verify_point_v1(
    commitment: ?*const [48]u8,
    z: ?*const [32]u8,
    y: ?*const [32]u8,
    proof: ?*const [48]u8,
) callconv(.c) c_int {
    const setup = @import("crypto").kzg_setup;
    const c = commitment orelse return -1;
    const x = z orelse return -1;
    const value = y orelse return -1;
    const p = proof orelse return -1;
    setup.initPointEval() catch return -1;
    const valid = setup.verifyKZGProofThreadSafe(
        @ptrCast(c),
        @ptrCast(x),
        @ptrCast(value),
        @ptrCast(p),
    ) catch return -1;
    return @intFromBool(valid);
}
