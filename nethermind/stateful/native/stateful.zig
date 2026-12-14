const std = @import("std");
const evm = @import("evm");
const primitives = @import("voltaire");
const keccak_fast = @import("crypto").keccak_fast;

pub const guillotine_embedded = true;
const alloc = std.heap.c_allocator;
const Db = evm.NethermindHostDb;
const tier2 = true;
const settings: evm.EvmConfig = .{
    .eips = .{ .hardfork = .OSAKA },
    .block_gas_limit = 1_000_000_000_000,
    .memory_limit = 768 * 1024 * 1024,
    .DatabaseType = Db,
    .enable_fusion = true,
    .enable_keccak_cache = true,
    .enable_jit = tier2,
    .enable_cold_tier0 = true,
    .cold_tier0_osr_gas = 50_000,
    .fusion_profile = .default,
    .tier_policy = .{
        .admission = .self_gas,
        .call_threshold = 2,
        .min_code_bytes = 256,
        .gas_min = 500_000,
        .gas_per_byte = 512,
        .compile_floor_bytes = 512,
        .cache_capacity = 2048,
        .max_native_bytes = 64 * 1024 * 1024,
        .compile = .sync,
        .enable_templates = false,
        .llvm_threshold = 0,
    },
    .tracer_config = .disabled,
};
const Machine = evm.Evm(settings);
const policy = settings.tier_policy;
comptime {
    if (!settings.enable_fusion or !std.meta.eql(settings.fusion_profile, @as(@TypeOf(settings.fusion_profile), .default)) or !settings.enable_keccak_cache or !settings.enable_jit or
        policy.llvm_threshold != 0 or policy.llvm_workers != 0 or policy.llvm_standalone or policy.admission != .self_gas or
        policy.call_threshold != 2 or policy.min_code_bytes != 256 or policy.compile != .sync or policy.gas_min != 500000 or
        policy.gas_per_byte != 512 or policy.compile_floor_bytes != 512 or policy.cache_capacity != 2048 or policy.max_native_bytes != 67108864)
        @compileError("unexpected direct configuration");
}

// Worker-local counter accumulation: each worker updates its own cache-line-aligned
// counters without cross-core atomic contention. A small mutex-protected list
// aggregates live + retired worker counters only in `nm_stats_v1` and `nm_free`.
const num_totals = 11;
var stats_lock: std.atomic.Mutex = .unlocked;
var retired_totals: [num_totals]u64 = @splat(0);
var live_workers_head: ?*Worker = null;

fn lockStats() void {
    while (!stats_lock.tryLock()) std.atomic.spinLoopHint();
}

export fn nm_stats_v1(out: [*]u64) void {
    const options = [_]u64{
        Machine.KeccakCache.num_entries,
        Machine.KeccakCache.max_input_len,
        @intFromBool(settings.enable_fusion),
        @intFromBool(Machine.cold_tier0_enabled),
        @intFromBool(Machine.JitBridge.supported),
        @intFromBool(Machine.JitBridge.tier3.mode != .off),
        policy.call_threshold,
        policy.min_code_bytes,
        policy.gas_min,
        policy.gas_per_byte,
        policy.compile_floor_bytes,
        policy.cache_capacity,
        policy.max_native_bytes,
    };
    for (options, 0..) |v, i| out[i] = v;

    lockStats();
    defer stats_lock.unlock();
    var sum = retired_totals;
    var cur = live_workers_head;
    while (cur) |w| : (cur = w.next_worker) {
        for (0..num_totals) |i| {
            sum[i] += @atomicLoad(u64, &w.local_totals[i], .monotonic);
        }
    }
    for (sum, 0..) |v, i| out[options.len + i] = v;
}

comptime {
    if (tier2 and !Machine.JitBridge.supported) @compileError("Tier 2 unavailable");
    if (!Machine.cold_tier0_enabled) @compileError("Cold Tier 0 unavailable");
}

const A = [20]u8;
const W = [32]u8;
const Address = evm.Primitives.Address;
const Host = *const fn (?*anyopaque, u32, ?*const A, ?*const W, ?[*]u8, usize) callconv(.c) isize;
const Ctx = struct { cb: Host, user: ?*anyopaque };
fn get(ptr: ?*anyopaque) *Ctx {
    return @ptrCast(@alignCast(ptr.?));
}
fn call(ptr: ?*anyopaque, op: u32, a: ?*const A, key: ?*const W, data: ?[*]u8, len: usize) callconv(.c) isize {
    const ctx = get(ptr);
    return ctx.cb(ctx.user, op, a, key, data, len);
}
fn account(ptr: ?*anyopaque, a: *const A, out: *evm.GuillotineHostAccount) callconv(.c) bool {
    var bytes: [40]u8 = @splat(0);
    const rc = call(ptr, 1, a, null, &bytes, bytes.len);
    out.* = .{ .exists = rc == 1, .balance = bytes[0..32].*, .nonce = std.mem.readInt(u64, bytes[32..40], .big) };
    return rc >= 0;
}
fn storage(ptr: ?*anyopaque, a: *const A, k: *const W, out: *W) callconv(.c) bool {
    return call(ptr, 2, a, k, out, 32) >= 0;
}
fn code(ptr: ?*anyopaque, a: *const A, buf: ?[*]u8, n: usize) callconv(.c) usize {
    return @intCast(@max(0, call(ptr, 3, a, null, buf, n)));
}
fn word(v: u256) W {
    var b: W = undefined;
    std.mem.writeInt(u256, &b, v, .big);
    return b;
}
fn addr(v: W) Address {
    return .{ .bytes = v[12..].* };
}
fn small(v: W) !u64 {
    return std.math.cast(u64, std.mem.readInt(u256, &v, .big)) orelse error.Overflow;
}

const Info = extern struct {
    gas: u64,
    left: u64,
    refund: u64,
    frames: u64,
    flags: u64,
    warms: usize,
    slots: usize,
    blobs: usize,
    calls: u64,
    hits: u64,
    jit: u64,
    native: u64,
    compiles: u64,
    attempts: u64,
    failures: u64,
    evictions: u64,
};

fn counters(vm: *Machine) [5]u64 {
    if (!tier2) return @splat(0);
    const j = &vm.jit_bridge;
    const c = if (j.cache) |*cache| cache else return .{ 0, 0, 0, j.stats.compile_failures, 0 };
    return .{ j.stats.native_frames, c.compiles, c.compile_attempts, j.stats.compile_failures, c.evictions };
}

const delta_bal_add: u8 = 0x01;
const delta_bal_sub: u8 = 0x02;
const delta_nonce_set: u8 = 0x04;
const delta_nonce_inc: u8 = 0x08;
const delta_create_if_absent: u8 = 0x10;
const delta_orig_absent: u8 = 0x20;

fn publishDeltaAccount(ptr: *Ctx, key: *const A, flags: u8, bal_delta: u256, nonce_val: u64) !void {
    var data: [41]u8 = undefined;
    data[0] = flags;
    std.mem.writeInt(u256, data[1..33], bal_delta, .big);
    std.mem.writeInt(u64, data[33..41], nonce_val, .big);
    if (call(ptr, 21, key, null, &data, data.len) < 0) return error.Write;
}

fn publish(vm: *Machine, db: *Db, ptr: *Ctx) !void {
    // Publish only accounts that were actually mutated in surviving snapshots and differ
    // from their initial host state (or were newly created in this transaction).
    for (db.dirty_account_log.items) |key| {
        const meta = db.loaded_accounts.get(key) orelse continue;
        const a = (try db.inner.get_account(key)) orelse continue;
        const created = vm.was_created_in_tx(.{ .bytes = key });
        const changed = if (meta.orig_exists)
            (a.balance != meta.orig_balance or a.nonce != meta.orig_nonce)
        else
            (a.balance != 0 or a.nonce != 0 or created);
        if (changed) {
            if (db.host_v4_ops) {
                if (meta.orig_exists) {
                    var flags: u8 = 0;
                    var bal_delta: u256 = 0;
                    var nonce_val: u64 = 0;
                    if (a.balance > meta.orig_balance) {
                        flags |= delta_bal_add;
                        bal_delta = a.balance - meta.orig_balance;
                    } else if (a.balance < meta.orig_balance) {
                        flags |= delta_bal_sub;
                        bal_delta = meta.orig_balance - a.balance;
                    }
                    if (a.nonce > meta.orig_nonce) {
                        flags |= delta_nonce_inc;
                        nonce_val = a.nonce - meta.orig_nonce;
                    } else if (a.nonce < meta.orig_nonce) {
                        flags |= delta_nonce_set;
                        nonce_val = a.nonce;
                    }
                    if (flags != 0) try publishDeltaAccount(ptr, &key, flags, bal_delta, nonce_val);
                } else if (a.balance != 0 or a.nonce != 0) {
                    var flags: u8 = delta_orig_absent;
                    if (a.balance != 0) flags |= delta_bal_add;
                    if (a.nonce != 0) flags |= delta_nonce_set;
                    try publishDeltaAccount(ptr, &key, flags, a.balance, a.nonce);
                }
            } else {
                var data: [40]u8 = undefined;
                std.mem.writeInt(u256, data[0..32], a.balance, .big);
                std.mem.writeInt(u64, data[32..], a.nonce, .big);
                if (call(ptr, 6, &key, null, &data, 40) < 0) return error.Write;
            }
        }
        if (created) {
            // A created account can have no deployed runtime code. This also
            // occurs on the top-level create before the client deposits the output.
            const bytes = try vm.get_code(.{ .bytes = key });
            if (call(ptr, 7, &key, null, @constCast(bytes.ptr), bytes.len) < 0) return error.Write;
        }
    }

    // Publish lazy v4 balance deltas for accounts that were never hydrated into `loaded_accounts`.
    if (db.host_v4_ops and db.pending_balances.count() != 0) {
        const keys = db.pending_balances.keys();
        const vals = db.pending_balances.values();
        for (keys, vals) |key, pending| {
            if (db.loaded_accounts.contains(key)) return error.LogMismatch;
            if (pending.isZero()) continue;
            const flags: u8 = if (!pending.negative)
                (delta_bal_add | delta_create_if_absent)
            else
                delta_bal_sub;
            try publishDeltaAccount(ptr, &key, flags, pending.magnitude, 0);
        }
    }

    // Publish only modified storage slots, skipping the scan entirely when no SSTORE ran.
    if (db.storage_written) {
        var batch: [64 * 96]u8 = undefined;
        var used: usize = 0;
        var owner: A = undefined;
        if (db.storage_cleared) {
            if (db.loaded_storage.count() != db.loaded_storage_log.items.len) return error.LogMismatch;
            for (db.loaded_storage_log.items) |entry| {
                const k = entry.slot;
                const next = try db.inner.get_storage(k.address, k.key);
                if (entry.original == next) continue;
                if (used != 0 and (used == batch.len or !std.mem.eql(u8, &owner, &k.address))) {
                    if (call(ptr, 8, &owner, null, &batch, used) < 0) return error.Write;
                    used = 0;
                }
                if (used == 0) owner = k.address;
                batch[used..][0..32].* = word(k.key);
                batch[used + 32 ..][0..32].* = word(entry.original);
                batch[used + 64 ..][0..32].* = word(next);
                used += 96;
            }
        } else {
            for (db.dirty_storage_log.items) |k| {
                const slot_meta = db.loaded_storage.get(k) orelse continue;
                const next = try db.inner.get_storage(k.address, k.key);
                if (slot_meta.original == next) continue;
                if (used != 0 and (used == batch.len or !std.mem.eql(u8, &owner, &k.address))) {
                    if (call(ptr, 8, &owner, null, &batch, used) < 0) return error.Write;
                    used = 0;
                }
                if (used == 0) owner = k.address;
                batch[used..][0..32].* = word(k.key);
                batch[used + 32 ..][0..32].* = word(slot_meta.original);
                batch[used + 64 ..][0..32].* = word(next);
                used += 96;
            }
        }
        if (used != 0 and call(ptr, 8, &owner, null, &batch, used) < 0) return error.Write;
    }

    var destroyed = vm.self_destruct.iterator();
    while (destroyed.next()) |e| {
        if (call(ptr, 9, &e.key_ptr.bytes, null, null, 0) < 0) return error.Write;
    }
    for (try vm.materializeLogsInCallArena()) |log| {
        var topics: [4]W = undefined;
        for (log.topics, 0..) |v, i| topics[i] = word(v);
        if (call(ptr, @intCast(10 + log.topics.len), &log.address.bytes, &topics[0], @constCast(log.data.ptr), log.data.len) < 0) return error.Write;
    }
}

const Program = struct { bytes: []const u8, hash: W };
const zero_word: W = @splat(0);

const Worker = struct {
    db: Db,
    vm: Machine,
    initialized: bool,
    seen_empty_top: bool,
    calls: u64,
    hits: u64,
    local_totals: [num_totals]u64 align(std.atomic.cache_line),
    prev_worker: ?*Worker,
    next_worker: ?*Worker,

    fn initDatabase(w: *Worker) void {
        w.db = Db.init(alloc, .{ .get_account = account, .get_storage = storage, .get_code = code }, null);
        w.db.host_extra = call;
    }

    /// Resolve top-level bytecode into the worker-owned padded `WorkerCodeStore`.
    /// Even when a host supplies `code_hash_hint` (v4), we verify exact byte equality
    /// on hits and full Keccak-256 on misses so a stale or corrupt hint fails closed.
    fn lookupTopLevel(w: *Worker, bytes: []const u8, code_hash_hint: ?*const W) !?Program {
        if (bytes.len == 0) {
            if (code_hash_hint) |hint| {
                if (!std.mem.eql(u8, hint, &zero_word) and !std.mem.eql(u8, hint, &primitives.EMPTY_CODE_HASH)) {
                    return error.HashMismatch;
                }
            }
            if (w.seen_empty_top) {
                w.hits += 1;
            } else {
                w.seen_empty_top = true;
            }
            return Program{ .bytes = &.{}, .hash = primitives.EMPTY_CODE_HASH };
        }
        if (bytes.len > Db.CodeStore.max_single_bytes) {
            if (code_hash_hint) |hint| {
                if (!std.mem.eql(u8, hint, &zero_word)) {
                    var actual: W = undefined;
                    keccak_fast.keccak256Bytes(bytes, &actual);
                    if (!std.mem.eql(u8, &actual, hint)) return error.HashMismatch;
                }
            }
            return null;
        }
        if (code_hash_hint) |hint| {
            if (!std.mem.eql(u8, hint, &zero_word)) {
                if (w.db.code_store.lookupByHash(hint.*)) |hit| {
                    if (hit.bytes.len != bytes.len or !std.mem.eql(u8, hit.bytes, bytes)) {
                        return error.HashMismatch;
                    }
                    w.hits += 1;
                    return Program{ .bytes = hit.bytes, .hash = hit.hash };
                }
                var actual: W = undefined;
                keccak_fast.keccak256Bytes(bytes, &actual);
                if (!std.mem.eql(u8, &actual, hint)) return error.HashMismatch;
                const inserted = (try w.db.code_store.insertVerified(actual, bytes)) orelse return null;
                return Program{ .bytes = inserted.bytes, .hash = inserted.hash };
            }
        }
        if (try w.db.code_store.getOrPutExactBytes(bytes)) |found| {
            if (found.hit) w.hits += 1;
            return Program{ .bytes = found.entry.bytes, .hash = found.entry.hash };
        }
        return null;
    }
};

// Read the actual compiled frame flag and TLS state without initializing it.
// The upstream bypass is presence-based, including an empty environment value.
export fn nm_keccak_state() c_int {
    if (comptime !Machine.Frame.config.enable_keccak_cache) @compileError("Keccak cache required");
    if (std.c.getenv("GUILLOTINE_NO_KECCAK_CACHE") != null) return -2;
    return Machine.KeccakCache.status();
}

export fn nm_new() ?*Worker {
    if (nm_keccak_state() < 0) return null;
    const w = alloc.create(Worker) catch return null;
    w.initDatabase();
    w.initialized = false;
    w.seen_empty_top = false;
    w.calls = 0;
    w.hits = 0;
    w.local_totals = @splat(0);
    w.prev_worker = null;
    w.next_worker = null;

    lockStats();
    w.next_worker = live_workers_head;
    if (live_workers_head) |head| head.prev_worker = w;
    live_workers_head = w;
    stats_lock.unlock();
    return w;
}

export fn nm_free(maybe_w: ?*Worker) void {
    const w = maybe_w orelse return;
    lockStats();
    for (0..num_totals) |i| {
        retired_totals[i] += @atomicLoad(u64, &w.local_totals[i], .monotonic);
    }
    if (w.prev_worker) |prev| {
        prev.next_worker = w.next_worker;
    } else if (live_workers_head == w) {
        live_workers_head = w.next_worker;
    }
    if (w.next_worker) |next| {
        next.prev_worker = w.prev_worker;
    }
    stats_lock.unlock();

    if (w.initialized) w.vm.deinit();
    w.db.deinit();
    alloc.destroy(w);
}

const flag_static: u64 = 1;
const flag_create: u64 = 2;
const flag_host_v4_ops: u64 = 4;
const flag_cancelable: u64 = 8;
const nm_cancelled_rc: c_int = -8;

fn execute(
    w: *Worker,
    ctx: *Ctx,
    info: *Info,
    words: [*]const W,
    bytes: []const u8,
    input: []const u8,
    code_hash_hint: ?*const W,
    allow_v4_flags: bool,
) !c_int {
    const db = &w.db;
    if (db.user_ctx != null or db.direct_root) return error.WorkerBusy;

    db.code_store.beginRoot();
    defer db.code_store.endRoot();

    // Bound retained program payload even for an oversized ABI input.
    const registered: ?Program = try w.lookupTopLevel(bytes, code_hash_hint);

    db.user_ctx = ctx;
    defer db.user_ctx = null;
    db.direct_root = true;
    defer db.direct_root = false;
    db.host_v4_ops = allow_v4_flags and (info.flags & flag_host_v4_ops != 0);
    defer db.host_v4_ops = false;
    db.cancel_enabled = allow_v4_flags and (info.flags & flag_cancelable != 0);
    defer db.cancel_enabled = false;
    db.cancelled = false;
    defer db.cancelled = false;
    db.cancel_counter = 0;
    db.proof = 0;
    db.context_reads = 0;

    try db.begin_ephemeral_view();
    defer db.discard_ephemeral_view();

    const saved = registered orelse blk: {
        const once = try db.inner.set_code_and_slice(bytes);
        break :blk Program{ .bytes = once.bytes, .hash = once.hash };
    };

    w.calls += 1;
    info.calls = w.calls;
    info.hits = w.hits;

    var block = evm.BlockInfo.init();
    db.chain_id_word = std.mem.readInt(u256, &words[0], .big);
    block.chain_id = @truncate(db.chain_id_word.?);
    block.number = try small(words[1]);
    block.timestamp = try small(words[2]);
    block.gas_limit = try small(words[3]);
    block.coinbase = addr(words[4]);
    block.prev_randao = words[5];
    block.base_fee = try small(words[6]);
    block.blob_base_fee = try small(words[7]);
    block.blob_versioned_hashes = words[13..][0..info.blobs];

    const vm = &w.vm;
    const context = evm.TransactionContext{
        .gas_limit = info.gas,
        .chain_id = block.chain_id,
        .coinbase = block.coinbase,
        .blob_base_fee = block.blob_base_fee,
        .blob_versioned_hashes = block.blob_versioned_hashes,
        .is_blob_transaction = info.blobs != 0,
    };
    const price = std.mem.readInt(u256, &words[8], .big);
    if (!w.initialized) {
        try vm.initInPlace(alloc, db, block, context, price, addr(words[9]));
        w.initialized = true;
    } else {
        vm.setBlockInfo(block);
        vm.context = context;
        vm.gas_price = price;
        vm.origin = addr(words[9]);
    }
    defer {
        vm.resetForTx();
        vm.warm_slots_db_ptr = 0;
        vm.context.blob_versioned_hashes = &.{};
        vm.block_info.blob_versioned_hashes = &.{};
    }

    try vm.warmPrecompiles();
    const warm = words + 13 + info.blobs;
    for (0..info.warms) |i| _ = try vm.access_address(addr(warm[i]));
    const slots = warm + info.warms;
    for (0..info.slots) |i| _ = try vm.access_storage_slot(addr(slots[2 * i]), std.mem.readInt(u256, &slots[2 * i + 1], .big));
    const target = addr(words[10]);
    if (info.flags & flag_create != 0) try vm.register_created_contract(target);
    if (tier2) vm.jit_bridge.wide_chain = db.chain_id_word.? > std.math.maxInt(u64);

    const before = counters(vm);
    const pc0 = Machine.nmTier1();
    const cold = Machine.KeccakCache.status() == 0;

    // Both `WorkerCodeStore` and `inner.set_code_and_slice` pad with `code_pad.len` trailing zeros.
    const r = vm.executePreFundedCode(
        .{ .bytes = saved.bytes, .hash = saved.hash, .has_sentinel = true },
        input,
        info.gas,
        target,
        addr(words[11]),
        std.mem.readInt(u256, &words[12], .big),
        info.flags & flag_static != 0,
        0,
    );

    const after = counters(vm);
    info.jit = @intFromBool(tier2);
    info.native = after[0] - before[0];
    info.compiles = after[1] - before[1];
    info.attempts = after[2] - before[2];
    info.failures = after[3] - before[3];
    info.evictions = after[4] - before[4];
    if (info.native > db.proof) return error.Counters;
    info.frames = db.proof;

    const sample = [num_totals]u64{
        1,
        info.frames,
        info.native,
        info.compiles,
        info.attempts,
        info.failures,
        info.evictions,
        Machine.nmTier1() -% pc0,
        @intFromBool(cold),
        @intFromBool(Machine.KeccakCache.status() == 2),
        @intFromBool(w.calls == 1),
    };
    for (sample, 0..) |value, i| {
        if (value != 0) {
            @atomicStore(u64, &w.local_totals[i], w.local_totals[i] + value, .monotonic);
        }
    }

    // Speculative cancellation: cleanly unwind without publishing or poisoning the worker.
    if (db.cancelled or db.checkCancelled()) {
        if (db.failure != null) return error.Execution;
        return nm_cancelled_rc;
    }

    if (Machine.KeccakCache.status() < 0 or db.failure != null or vm.host_failure != null or r.gas_left > info.gas or db.proof == 0)
        return error.Execution;

    if (r.halt_reason == .out_of_gas) db.context_reads |= Db.ctx_out_of_gas;
    if (allow_v4_flags) {
        info.flags = (info.flags & 0xFFFF_FFFF) | (@as(u64, db.context_reads) << 32);
    }

    info.left = r.gas_left;
    info.refund = 0;
    if (r.success or r.reverted) {
        if (call(ctx, 15, null, null, @constCast(r.output.ptr), r.output.len) < 0) return error.Output;
        if (r.reverted) return 12;
        info.refund = @intCast(vm.gas_refund_counter);
        try publish(vm, db, ctx);
        return 0;
    }
    return switch (r.halt_reason) {
        .out_of_gas => 4,
        .invalid_instruction, .undefined_instruction => 1,
        .stack_overflow => 2,
        .stack_underflow => 3,
        .bad_jump_destination => 5,
        .invalid_memory_access => 6,
        .static_mode_violation => 7,
        else => error.UnknownHalt,
    };
}

export fn nm_execute_osaka_v3(
    maybe_w: ?*Worker,
    cb: Host,
    user: ?*anyopaque,
    maybe_info: ?*Info,
    maybe_words: ?[*]const W,
    bytes: ?[*]const u8,
    n: usize,
    input: ?[*]const u8,
    m: usize,
) c_int {
    const w = maybe_w orelse return -1;
    const info = maybe_info orelse return -1;
    const words = maybe_words orelse return -1;
    info.left = 0;
    info.frames = 0;
    info.refund = 0;
    var ctx = Ctx{ .cb = cb, .user = user };
    if (info.gas > 1_000_000_000_000 or (n != 0 and bytes == null) or (m != 0 and input == null)) return -1;
    const code_slice = if (bytes) |p| p[0..n] else &.{};
    const input_slice = if (input) |p| p[0..m] else &.{};
    return execute(w, &ctx, info, words, code_slice, input_slice, null, false) catch |err| {
        std.debug.print("stateful host failure {s}\n", .{@errorName(err)});
        return -1;
    };
}

export fn nm_execute_osaka_v4(
    maybe_w: ?*Worker,
    cb: Host,
    user: ?*anyopaque,
    maybe_info: ?*Info,
    maybe_words: ?[*]const W,
    bytes: ?[*]const u8,
    n: usize,
    input: ?[*]const u8,
    m: usize,
    code_hash: ?*const W,
) c_int {
    const w = maybe_w orelse return -1;
    const info = maybe_info orelse return -1;
    const words = maybe_words orelse return -1;
    info.left = 0;
    info.frames = 0;
    info.refund = 0;
    var ctx = Ctx{ .cb = cb, .user = user };
    if (info.gas > 1_000_000_000_000 or (n != 0 and bytes == null) or (m != 0 and input == null)) return -1;
    const code_slice = if (bytes) |p| p[0..n] else &.{};
    const input_slice = if (input) |p| p[0..m] else &.{};
    return execute(w, &ctx, info, words, code_slice, input_slice, code_hash, true) catch |err| {
        std.debug.print("stateful host failure {s}\n", .{@errorName(err)});
        return -1;
    };
}

comptime {
    if (@import("build_options").llvm_jit or evm.jit.llvm.enabled or Machine.JitBridge.tier3.mode != .off or Machine.JitBridge.tier3.standalone)
        @compileError("No Tier 3");
    if (Machine.KeccakCache.num_entries != 131072 or Machine.KeccakCache.max_input_len != 87)
        @compileError("Keccak configuration");
}

export fn nm_no_llvm_v1() c_int {
    return 1;
}
