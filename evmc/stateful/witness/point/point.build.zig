const std = @import("std");
const lib_build = @import("lib/build.zig");

pub fn build(b: *std.Build) void {
    const target = b.standardTargetOptions(.{});
    const optimize = b.standardOptimizeOption(.{});
    const blst_lib = lib_build.BlstLib.createBlstLibrary(b, target, optimize);
    const c_kzg_lib = lib_build.CKzgLib.createCKzgLibrary(b, target, optimize, blst_lib);
    // Create c_kzg module with proper bindings root
    const c_kzg_mod = b.addModule("c_kzg", .{
        .root_source_file = b.path("lib/c-kzg-4844/bindings/zig/root.zig"),
        .target = target,
        .optimize = optimize,
    });
    c_kzg_mod.linkLibrary(c_kzg_lib);
    c_kzg_mod.linkLibrary(blst_lib);
    c_kzg_mod.addIncludePath(b.path("lib/c-kzg-4844/src"));
    c_kzg_mod.addIncludePath(b.path("lib/c-kzg-4844/blst/bindings"));
    // Zig 0.17 removed @cImport; C headers are translated by the build system.
    const ckzg_c = b.addTranslateC(.{
        .root_source_file = b.path("lib/c-kzg-4844/src/ckzg.h"),
        .target = target,
        .optimize = optimize,
    });
    ckzg_c.addIncludePath(b.path("lib/c-kzg-4844/src"));
    ckzg_c.addIncludePath(b.path("lib/c-kzg-4844/blst/bindings"));
    c_kzg_mod.addImport("ckzg_c", ckzg_c.createModule());
    const blst_c = b.addTranslateC(.{
        .root_source_file = b.path("lib/c-kzg-4844/blst/bindings/blst.h"),
        .target = target,
        .optimize = optimize,
    });
    c_kzg_mod.addImport("blst_c", blst_c.createModule());

    // Crypto module - export for external packages
    const crypto_mod = b.addModule("crypto", .{
        .root_source_file = b.path("src/crypto/root.zig"),
        .target = target,
        .optimize = optimize,
    });
    crypto_mod.addImport("c_kzg", c_kzg_mod);
    const api = b.createModule(.{
        .root_source_file = b.path("point.zig"),
        .target = target,
        .optimize = optimize,
        .strip = true,
        .link_libc = true,
    });
    api.addImport("crypto", crypto_mod);
    b.installArtifact(b.addLibrary(.{
        .name = "point",
        .linkage = .dynamic,
        .root_module = api,
    }));
}
