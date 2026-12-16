const std = @import("std");

const EVMC_STATIC: u32 = 1 << 0;

const EvmcBytes32 = extern struct { bytes: [32]u8 };
const EvmcAddress = extern struct { bytes: [20]u8 };

const EvmcCallKind = enum(c_int) {
    call = 0,
    delegatecall = 1,
    callcode = 2,
    create = 3,
    create2 = 4,
    eofcreate = 5,
    _,
};

const EvmcStatusCode = enum(c_int) {
    success = 0,
    failure = 1,
    revert = 2,
    out_of_gas = 3,
    invalid_instruction = 4,
    undefined_instruction = 5,
    stack_overflow = 6,
    stack_underflow = 7,
    bad_jump_destination = 8,
    invalid_memory_access = 9,
    call_depth_exceeded = 10,
    static_mode_violation = 11,
    precompile_failure = 12,
    contract_validation_failure = 13,
    argument_out_of_range = 14,
    wasm_unreachable_instruction = 15,
    wasm_trap = 16,
    insufficient_balance = 17,
    internal_error = -1,
    rejected = -2,
    out_of_memory = -3,
};

const EvmcRevision = enum(c_int) {
    frontier = 0,
    homestead = 1,
    tangerine_whistle = 2,
    spurious_dragon = 3,
    byzantium = 4,
    constantinople = 5,
    petersburg = 6,
    istanbul = 7,
    berlin = 8,
    london = 9,
    paris = 10,
    shanghai = 11,
    cancun = 12,
    prague = 13,
    osaka = 14,
    _,
};

const EvmcSetOptionResult = enum(c_int) {
    success = 0,
    invalid_name = 1,
    invalid_value = 2,
};

const EvmcStorageStatus = enum(c_int) {
    assigned = 0,
    added = 1,
    deleted = 2,
    modified = 3,
    deleted_added = 4,
    modified_deleted = 5,
    deleted_restored = 6,
    added_deleted = 7,
    modified_restored = 8,
};

const EvmcAccessStatus = enum(c_int) {
    cold = 0,
    warm = 1,
};

const EvmcMessage = extern struct {
    kind: EvmcCallKind = .call,
    flags: u32 = 0,
    depth: i32 = 0,
    gas: i64 = 1_000_000,
    recipient: EvmcAddress = .{ .bytes = @splat(0) },
    sender: EvmcAddress = .{ .bytes = @splat(0) },
    input_data: ?[*]const u8 = null,
    input_size: usize = 0,
    value: EvmcBytes32 = .{ .bytes = @splat(0) },
    create2_salt: EvmcBytes32 = .{ .bytes = @splat(0) },
    code_address: EvmcAddress = .{ .bytes = @splat(0) },
    code: ?[*]const u8 = null,
    code_size: usize = 0,
};

const EvmcTxContext = extern struct {
    tx_gas_price: EvmcBytes32 = .{ .bytes = @splat(0) },
    tx_origin: EvmcAddress = .{ .bytes = @splat(0) },
    block_coinbase: EvmcAddress = .{ .bytes = @splat(0) },
    block_number: i64 = 0,
    block_timestamp: i64 = 0,
    block_gas_limit: i64 = 0,
    block_prev_randao: EvmcBytes32 = .{ .bytes = @splat(0) },
    chain_id: EvmcBytes32 = .{ .bytes = @splat(0) },
    block_base_fee: EvmcBytes32 = .{ .bytes = @splat(0) },
    blob_base_fee: EvmcBytes32 = .{ .bytes = @splat(0) },
    blob_hashes: ?[*]const EvmcBytes32 = null,
    blob_hashes_count: usize = 0,
    initcodes: ?[*]const EvmcBytes32 = null,
    initcodes_count: usize = 0,
};

const EvmcHostContext = opaque {};
const EvmcReleaseResultFn = *const fn (*const EvmcResult) callconv(.c) void;

const EvmcResult = extern struct {
    status_code: EvmcStatusCode,
    gas_left: i64,
    gas_refund: i64,
    output_data: ?[*]const u8,
    output_size: usize,
    release: ?EvmcReleaseResultFn,
    create_address: EvmcAddress,
    padding: [4]u8 = .{ 0, 0, 0, 0 },
};

const EvmcHostInterface = extern struct {
    account_exists: *const fn (?*EvmcHostContext, *const EvmcAddress) callconv(.c) bool,
    get_storage: *const fn (?*EvmcHostContext, *const EvmcAddress, *const EvmcBytes32) callconv(.c) EvmcBytes32,
    set_storage: *const fn (?*EvmcHostContext, *const EvmcAddress, *const EvmcBytes32, *const EvmcBytes32) callconv(.c) EvmcStorageStatus,
    get_balance: *const fn (?*EvmcHostContext, *const EvmcAddress) callconv(.c) EvmcBytes32,
    get_code_size: *const fn (?*EvmcHostContext, *const EvmcAddress) callconv(.c) usize,
    get_code_hash: *const fn (?*EvmcHostContext, *const EvmcAddress) callconv(.c) EvmcBytes32,
    copy_code: *const fn (?*EvmcHostContext, *const EvmcAddress, usize, [*]u8, usize) callconv(.c) usize,
    selfdestruct: *const fn (?*EvmcHostContext, *const EvmcAddress, *const EvmcAddress) callconv(.c) bool,
    call: *const fn (?*EvmcHostContext, *const EvmcMessage) callconv(.c) EvmcResult,
    get_tx_context: *const fn (?*EvmcHostContext) callconv(.c) EvmcTxContext,
    get_block_hash: *const fn (?*EvmcHostContext, i64) callconv(.c) EvmcBytes32,
    emit_log: *const fn (?*EvmcHostContext, *const EvmcAddress, ?[*]const u8, usize, ?[*]const EvmcBytes32, usize) callconv(.c) void,
    access_account: *const fn (?*EvmcHostContext, *const EvmcAddress) callconv(.c) EvmcAccessStatus,
    access_storage: *const fn (?*EvmcHostContext, *const EvmcAddress, *const EvmcBytes32) callconv(.c) EvmcAccessStatus,
    get_transient_storage: *const fn (?*EvmcHostContext, *const EvmcAddress, *const EvmcBytes32) callconv(.c) EvmcBytes32,
    set_transient_storage: *const fn (?*EvmcHostContext, *const EvmcAddress, *const EvmcBytes32, *const EvmcBytes32) callconv(.c) void,
};

const EvmcVm = extern struct {
    abi_version: c_int,
    name: [*:0]const u8,
    version: [*:0]const u8,
    destroy: *const fn (*EvmcVm) callconv(.c) void,
    execute: *const fn (*EvmcVm, ?*const EvmcHostInterface, ?*EvmcHostContext, EvmcRevision, *const EvmcMessage, ?[*]const u8, usize) callconv(.c) EvmcResult,
    get_capabilities: *const fn (*EvmcVm) callconv(.c) u32,
    set_option: ?*const fn (*EvmcVm, [*:0]const u8, ?[*:0]const u8) callconv(.c) EvmcSetOptionResult,
};

const TierStats = extern struct {
    jit_supported: u64 = 0,
    jit_enabled: u64 = 0,
    keccak_cache: u64 = 0,
    call_threshold: u64 = 0,
    native_frames: u64 = 0,
    compiled: u64 = 0,
    interpreted_frames: u64 = 0,
    compile_failures: u64 = 0,
    unhashed_frames: u64 = 0,
    contention_frames: u64 = 0,
};

const WbStats = extern struct {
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
};

const WbLoadFn = *const fn (?*EvmcHostContext, *const [20]u8, *const [32]u8, *[32]u8, *[32]u8) callconv(.c) c_int;
const WbApplyFn = *const fn (?*EvmcHostContext, *const [20]u8, [*]const u8, usize) callconv(.c) c_int;
const ExecuteIntoFn = *const fn (*EvmcVm, ?*const EvmcHostInterface, ?*EvmcHostContext, EvmcRevision, *const EvmcMessage, ?[*]const u8, usize, ?[*]u8, usize) callconv(.c) EvmcResult;
const FastCallReqV1 = extern struct {
    kind: EvmcCallKind,
    flags: u32,
    depth: i32,
    prague_delegation: u32,
    available_gas: u64,
    requested_gas: u64,
    cold_surcharge: u64,
    warm_delegate_cost: u64,
    cold_delegate_cost: u64,
    recipient: EvmcAddress,
    sender: EvmcAddress,
    code_address: EvmcAddress,
    _addr_pad: [4]u8 = .{ 0, 0, 0, 0 },
    value: EvmcBytes32,
    input_data: ?[*]const u8,
    input_size: usize,
    extra_gas: u64 = 0,
    forwarded_gas: u64 = 0,
    oog: u8 = 0,
    _pad: [7]u8 = .{ 0, 0, 0, 0, 0, 0, 0 },
};
comptime {
    if (@sizeOf(FastCallReqV1) != 192) @compileError("FastCallReqV1 ABI size mismatch");
}
const FastCallFnV1 = *const fn (?*EvmcHostContext, *FastCallReqV1) callconv(.c) EvmcResult;
const BindFastCallFn = *const fn (?*EvmcVm, ?FastCallFnV1) callconv(.c) c_int;
const CreateFn = *const fn () callconv(.c) ?*EvmcVm;
const GetStatsFn = *const fn (?*EvmcVm, ?*TierStats) callconv(.c) bool;
const BindWbFn = *const fn (?*EvmcVm, ?WbLoadFn, ?WbApplyFn) callconv(.c) c_int;
const WbStatsFn = *const fn (?*EvmcVm, ?*WbStats) callconv(.c) c_int;

const LoadedLib = struct {
    handle: *anyopaque,
    create: CreateFn,
    get_stats: GetStatsFn,
    bind_wb: BindWbFn,
    wb_stats: WbStatsFn,
    execute_into: ?ExecuteIntoFn = null,
    bind_fast_call: ?BindFastCallFn = null,

    fn open(path: [*:0]const u8) !LoadedLib {
        const h = std.c.dlopen(path, if (@hasField(std.c.RTLD, "LOCAL")) .{ .NOW = true, .LOCAL = true } else .{ .NOW = true }) orelse return error.DlOpenFailed;
        return .{
            .handle = h,
            .create = @ptrCast(@alignCast(std.c.dlsym(h, "evmc_create_guillotine") orelse return error.MissingSymbol)),
            .get_stats = @ptrCast(@alignCast(std.c.dlsym(h, "guillotine_evmc_get_stats") orelse return error.MissingSymbol)),
            .bind_wb = @ptrCast(@alignCast(std.c.dlsym(h, "guillotine_evmc_writeback_v1") orelse return error.MissingSymbol)),
            .wb_stats = @ptrCast(@alignCast(std.c.dlsym(h, "guillotine_evmc_writeback_stats_v1") orelse return error.MissingSymbol)),
            .execute_into = if (std.c.dlsym(h, "guillotine_evmc_execute_into_v1")) |p| @ptrCast(@alignCast(p)) else null,
            .bind_fast_call = if (std.c.dlsym(h, "guillotine_evmc_fast_call_v1")) |p| @ptrCast(@alignCast(p)) else null,
        };
    }

    fn makeVm(self: LoadedLib, wb_mode: u8, fusion: bool, jit: bool) !*EvmcVm {
        const vm = self.create() orelse return error.CreateFailed;
        const set = vm.set_option orelse return error.NoSetOption;
        if (set(vm, "fusion", if (fusion) "1" else "0") != .success) return error.SetOptionFailed;
        if (set(vm, "jit", if (jit) "1" else "0") != .success) return error.SetOptionFailed;
        if (wb_mode >= 1) {
            if (set(vm, "host_journal", "1") != .success) return error.SetOptionFailed;
        }
        if (wb_mode == 2) {
            if (self.bind_wb(vm, Host.wbLoad, Host.wbApply) != 1) return error.BindWbFailed;
        }
        return vm;
    }
};

fn u64ToBytes32(v: u64) EvmcBytes32 {
    var out: EvmcBytes32 = .{ .bytes = @splat(0) };
    std.mem.writeInt(u64, out.bytes[24..32], v, .big);
    return out;
}

fn addrTag(tag: u8) EvmcAddress {
    var a: EvmcAddress = .{ .bytes = @splat(0) };
    a.bytes[19] = tag;
    return a;
}

const SlotKey = struct { addr: [20]u8, key: [32]u8 };
const SlotVal = struct { orig: [32]u8, cur: [32]u8 };
const LogRec = struct {
    addr: [20]u8,
    topics_len: usize,
    topics: [4][32]u8,
    data_hash: u64,
    data_len: usize,
};

const Host = struct {
    alloc: std.mem.Allocator,
    vm: *EvmcVm,
    rev: EvmcRevision,
    cross_fork_child_rev: ?EvmcRevision = null,
    storage: std.AutoHashMap(SlotKey, SlotVal),
    transient: std.AutoHashMap(SlotKey, [32]u8),
    warm_accounts: std.AutoHashMap([20]u8, void),
    warm_slots: std.AutoHashMap(SlotKey, void),
    codes: std.AutoHashMap([20]u8, []const u8),
    balances: std.AutoHashMap([20]u8, u64),
    logs: std.ArrayList(LogRec) = .empty,
    blob_hashes: [2]EvmcBytes32,
    chain_id_override: ?EvmcBytes32 = null,
    execute_into: ?ExecuteIntoFn = null,
    host_journal: bool = true,
    call_count: u64 = 0,
    log_count: u64 = 0,
    sload_cb_count: u64 = 0,
    sstore_cb_count: u64 = 0,

    fn init(alloc: std.mem.Allocator, vm: *EvmcVm, rev: EvmcRevision, host_journal: bool) Host {
        return .{
            .alloc = alloc,
            .vm = vm,
            .rev = rev,
            .storage = std.AutoHashMap(SlotKey, SlotVal).init(alloc),
            .transient = std.AutoHashMap(SlotKey, [32]u8).init(alloc),
            .warm_accounts = std.AutoHashMap([20]u8, void).init(alloc),
            .warm_slots = std.AutoHashMap(SlotKey, void).init(alloc),
            .codes = std.AutoHashMap([20]u8, []const u8).init(alloc),
            .balances = std.AutoHashMap([20]u8, u64).init(alloc),
            .blob_hashes = .{ u64ToBytes32(0x1111_2222), u64ToBytes32(0x3333_4444) },
            .host_journal = host_journal,
        };
    }

    fn deinit(self: *Host) void {
        self.storage.deinit();
        self.transient.deinit();
        self.warm_accounts.deinit();
        self.warm_slots.deinit();
        self.codes.deinit();
        self.balances.deinit();
        self.logs.deinit(self.alloc);
    }

    fn clearTx(self: *Host) void {
        self.warm_accounts.clearRetainingCapacity();
        self.warm_slots.clearRetainingCapacity();
        self.transient.clearRetainingCapacity();
        self.logs.clearRetainingCapacity();
        var it = self.storage.valueIterator();
        while (it.next()) |v| v.orig = v.cur;
        self.call_count = 0;
        self.log_count = 0;
        self.sload_cb_count = 0;
        self.sstore_cb_count = 0;
    }

    fn fromCtx(ctx: ?*EvmcHostContext) *Host {
        return @ptrCast(@alignCast(ctx.?));
    }

    fn stateDigest(self: *const Host) u64 {
        var h = std.hash.Wyhash.init(0x5eed);
        // XOR-fold order-independent maps
        var stor_xor: u64 = 0;
        var st_it = self.storage.iterator();
        while (st_it.next()) |e| {
            var eh = std.hash.Wyhash.init(1);
            eh.update(&e.key_ptr.addr);
            eh.update(&e.key_ptr.key);
            eh.update(&e.value_ptr.cur);
            stor_xor ^= eh.final();
        }
        var tr_xor: u64 = 0;
        var tr_it = self.transient.iterator();
        while (tr_it.next()) |e| {
            var eh = std.hash.Wyhash.init(2);
            eh.update(&e.key_ptr.addr);
            eh.update(&e.key_ptr.key);
            eh.update(e.value_ptr);
            tr_xor ^= eh.final();
        }
        h.update(std.mem.asBytes(&stor_xor));
        h.update(std.mem.asBytes(&tr_xor));
        h.update(std.mem.asBytes(&self.logs.items.len));
        for (self.logs.items) |rec| {
            h.update(&rec.addr);
            h.update(std.mem.asBytes(&rec.topics_len));
            for (0..rec.topics_len) |i| h.update(&rec.topics[i]);
            h.update(std.mem.asBytes(&rec.data_hash));
            h.update(std.mem.asBytes(&rec.data_len));
        }
        return h.final();
    }

    fn classify(orig: [32]u8, cur: [32]u8, next: [32]u8) EvmcStorageStatus {
        const zero: [32]u8 = @splat(0);
        if (std.mem.eql(u8, &cur, &next)) return .assigned;
        if (std.mem.eql(u8, &orig, &cur)) {
            if (std.mem.eql(u8, &orig, &zero)) return .added;
            if (std.mem.eql(u8, &next, &zero)) return .deleted;
            return .modified;
        }
        if (std.mem.eql(u8, &orig, &next)) {
            if (std.mem.eql(u8, &orig, &zero)) return .added_deleted;
            if (std.mem.eql(u8, &cur, &zero)) return .deleted_restored;
            return .modified_restored;
        }
        if (std.mem.eql(u8, &cur, &zero)) return .deleted_added;
        if (std.mem.eql(u8, &next, &zero)) return .modified_deleted;
        return .assigned;
    }

    fn wbLoad(ctx: ?*EvmcHostContext, addr: *const [20]u8, key: *const [32]u8, orig: *[32]u8, cur: *[32]u8) callconv(.c) c_int {
        const self = fromCtx(ctx);
        const sk = SlotKey{ .addr = addr.*, .key = key.* };
        const gop = self.warm_slots.getOrPut(sk) catch return -1;
        if (self.storage.get(sk)) |v| {
            orig.* = v.orig;
            cur.* = v.cur;
        } else {
            orig.* = @splat(0);
            cur.* = @splat(0);
        }
        return if (gop.found_existing) 1 else 0;
    }

    fn wbApply(ctx: ?*EvmcHostContext, addr: *const [20]u8, records: [*]const u8, count: usize) callconv(.c) c_int {
        const self = fromCtx(ctx);
        for (0..count) |i| {
            const off = i * 96;
            var k: [32]u8 = undefined;
            var expected: [32]u8 = undefined;
            var v: [32]u8 = undefined;
            @memcpy(&k, records[off .. off + 32]);
            @memcpy(&expected, records[off + 32 .. off + 64]);
            @memcpy(&v, records[off + 64 .. off + 96]);
            const sk = SlotKey{ .addr = addr.*, .key = k };
            const gop = self.storage.getOrPut(sk) catch return 0;
            const cur: [32]u8 = if (gop.found_existing) gop.value_ptr.cur else @splat(0);
            if (!std.mem.eql(u8, &cur, &expected)) return 0;
            if (!gop.found_existing) gop.value_ptr.* = .{ .orig = @splat(0), .cur = v } else gop.value_ptr.cur = v;
        }
        return 1;
    }

    fn fastCall(ctx: ?*EvmcHostContext, req: *FastCallReqV1) callconv(.c) EvmcResult {
        const self = fromCtx(ctx);
        const warm = self.warm_accounts.getOrPut(req.code_address.bytes) catch unreachable;
        var extra: u64 = if (warm.found_existing) 0 else req.cold_surcharge;
        var exec_addr = req.code_address;
        if (req.prague_delegation != 0) {
            if (self.codes.get(req.code_address.bytes)) |c| {
                if (c.len == 23 and c[0] == 0xef and c[1] == 0x01 and c[2] == 0x00) {
                    var del_addr: [20]u8 = undefined;
                    @memcpy(&del_addr, c[3..23]);
                    const del_warm = self.warm_accounts.getOrPut(del_addr) catch unreachable;
                    extra +|= if (del_warm.found_existing) req.warm_delegate_cost else req.cold_delegate_cost;
                    exec_addr = .{ .bytes = del_addr };
                }
            }
        }
        req.extra_gas = extra;
        if (extra > req.available_gas) {
            req.oog = 1;
            req.forwarded_gas = 0;
            return .{
                .status_code = .out_of_gas,
                .gas_left = 0,
                .gas_refund = 0,
                .output_data = null,
                .output_size = 0,
                .release = null,
                .create_address = .{ .bytes = @splat(0) },
            };
        }
        const rem = req.available_gas - extra;
        const fwd = @min(req.requested_gas, rem - rem / 64);
        req.oog = 0;
        req.forwarded_gas = fwd;
        const msg = EvmcMessage{
            .kind = req.kind,
            .flags = req.flags,
            .depth = req.depth,
            .gas = @intCast(fwd),
            .recipient = req.recipient,
            .sender = req.sender,
            .input_data = req.input_data,
            .input_size = req.input_size,
            .value = req.value,
            .create2_salt = .{ .bytes = @splat(0) },
            .code_address = exec_addr,
            .code = null,
            .code_size = 0,
        };
        return call(ctx, &msg);
    }

    fn accountExists(ctx: ?*EvmcHostContext, addr: *const EvmcAddress) callconv(.c) bool {
        const self = fromCtx(ctx);
        return self.balances.contains(addr.bytes) or self.codes.contains(addr.bytes);
    }

    fn getStorage(ctx: ?*EvmcHostContext, addr: *const EvmcAddress, key: *const EvmcBytes32) callconv(.c) EvmcBytes32 {
        const self = fromCtx(ctx);
        self.sload_cb_count += 1;
        if (self.storage.get(.{ .addr = addr.bytes, .key = key.bytes })) |v| return .{ .bytes = v.cur };
        return .{ .bytes = @splat(0) };
    }

    fn setStorage(ctx: ?*EvmcHostContext, addr: *const EvmcAddress, key: *const EvmcBytes32, val: *const EvmcBytes32) callconv(.c) EvmcStorageStatus {
        const self = fromCtx(ctx);
        self.sstore_cb_count += 1;
        const sk = SlotKey{ .addr = addr.bytes, .key = key.bytes };
        const gop = self.storage.getOrPut(sk) catch unreachable;
        if (!gop.found_existing) gop.value_ptr.* = .{ .orig = @splat(0), .cur = @splat(0) };
        const st = classify(gop.value_ptr.orig, gop.value_ptr.cur, val.bytes);
        gop.value_ptr.cur = val.bytes;
        return st;
    }

    fn getBalance(ctx: ?*EvmcHostContext, addr: *const EvmcAddress) callconv(.c) EvmcBytes32 {
        const self = fromCtx(ctx);
        return u64ToBytes32(self.balances.get(addr.bytes) orelse 0);
    }

    fn getCodeSize(ctx: ?*EvmcHostContext, addr: *const EvmcAddress) callconv(.c) usize {
        const self = fromCtx(ctx);
        return if (self.codes.get(addr.bytes)) |c| c.len else 0;
    }

    fn getCodeHash(ctx: ?*EvmcHostContext, addr: *const EvmcAddress) callconv(.c) EvmcBytes32 {
        const self = fromCtx(ctx);
        const c = self.codes.get(addr.bytes) orelse return .{ .bytes = @splat(0) };
        if (c.len == 0) return .{ .bytes = @splat(0) };
        var out: EvmcBytes32 = .{ .bytes = @splat(0) };
        var h = std.hash.Wyhash.init(0xC0DE);
        h.update(c);
        std.mem.writeInt(u64, out.bytes[24..32], h.final(), .big);
        return out;
    }

    fn copyCode(ctx: ?*EvmcHostContext, addr: *const EvmcAddress, off: usize, out: [*]u8, size: usize) callconv(.c) usize {
        const self = fromCtx(ctx);
        const c = self.codes.get(addr.bytes) orelse return 0;
        if (off >= c.len) return 0;
        const n = @min(size, c.len - off);
        @memcpy(out[0..n], c[off .. off + n]);
        return n;
    }

    fn selfdestruct(_: ?*EvmcHostContext, _: *const EvmcAddress, _: *const EvmcAddress) callconv(.c) bool {
        return false;
    }

    fn call(ctx: ?*EvmcHostContext, msg: *const EvmcMessage) callconv(.c) EvmcResult {
        const self = fromCtx(ctx);
        self.call_count += 1;
        const code_addr = if (msg.kind == .delegatecall or msg.kind == .callcode or (msg.flags & 2) != 0) msg.code_address.bytes else msg.code_address.bytes;
        const code = self.codes.get(code_addr) orelse &.{};

        // Snapshot storage/transient/logs/warm sets if host_journal so reverts roll back cleanly.
        var saved_storage = self.storage.clone() catch unreachable;
        defer saved_storage.deinit();
        var saved_transient = self.transient.clone() catch unreachable;
        defer saved_transient.deinit();
        var saved_warm_acc = self.warm_accounts.clone() catch unreachable;
        defer saved_warm_acc.deinit();
        var saved_warm_slots = self.warm_slots.clone() catch unreachable;
        defer saved_warm_slots.deinit();
        const saved_logs_len = self.logs.items.len;

        const child_rev = self.cross_fork_child_rev orelse self.rev;
        const res = if (self.execute_into) |ei| blk: {
            var scratch: [512]u8 = undefined;
            var r = ei(self.vm, &iface, ctx, child_rev, msg, if (code.len > 0) code.ptr else null, code.len, &scratch, scratch.len);
            if (r.release == null and r.output_size > 0 and r.output_data == &scratch) {
                const copy = self.alloc.dupe(u8, scratch[0..r.output_size]) catch unreachable;
                r.output_data = copy.ptr;
                r.release = struct {
                    fn rel(rr: *const EvmcResult) callconv(.c) void {
                        if (rr.output_data) |p| std.heap.c_allocator.free(p[0..rr.output_size]);
                    }
                }.rel;
            }
            break :blk r;
        } else self.vm.execute(self.vm, &iface, ctx, child_rev, msg, if (code.len > 0) code.ptr else null, code.len);
        if (res.status_code != .success) {
            self.storage.deinit();
            self.storage = saved_storage.clone() catch unreachable;
            self.transient.deinit();
            self.transient = saved_transient.clone() catch unreachable;
            self.warm_accounts.deinit();
            self.warm_accounts = saved_warm_acc.clone() catch unreachable;
            self.warm_slots.deinit();
            self.warm_slots = saved_warm_slots.clone() catch unreachable;
            self.logs.shrinkRetainingCapacity(saved_logs_len);
        }
        return res;
    }

    fn getTxContext(ctx: ?*EvmcHostContext) callconv(.c) EvmcTxContext {
        const self = fromCtx(ctx);
        return .{
            .tx_gas_price = u64ToBytes32(25_000_000_000),
            .tx_origin = addrTag(0x99),
            .block_coinbase = addrTag(0xCB),
            .block_number = 22_000_000,
            .block_timestamp = 1_750_000_000,
            .block_gas_limit = 36_000_000,
            .block_prev_randao = u64ToBytes32(0xDEAD_BEEF_CAFE_BABE),
            .chain_id = self.chain_id_override orelse u64ToBytes32(1),
            .block_base_fee = u64ToBytes32(10_000_000_000),
            .blob_base_fee = u64ToBytes32(42),
            .blob_hashes = &self.blob_hashes,
            .blob_hashes_count = self.blob_hashes.len,
        };
    }

    fn getBlockHash(_: ?*EvmcHostContext, number: i64) callconv(.c) EvmcBytes32 {
        return u64ToBytes32(@as(u64, @intCast(number)) *% 0x9e3779b97f4a7c15);
    }

    fn emitLog(ctx: ?*EvmcHostContext, addr: *const EvmcAddress, data: ?[*]const u8, data_size: usize, topics: ?[*]const EvmcBytes32, topics_count: usize) callconv(.c) void {
        const self = fromCtx(ctx);
        self.log_count += 1;
        var rec: LogRec = .{
            .addr = addr.bytes,
            .topics_len = topics_count,
            .topics = @splat(@splat(0)),
            .data_hash = 0,
            .data_len = data_size,
        };
        if (topics) |tp| {
            for (0..@min(topics_count, 4)) |i| rec.topics[i] = tp[i].bytes;
        }
        if (data) |dp| {
            var h = std.hash.Wyhash.init(0x109);
            h.update(dp[0..data_size]);
            rec.data_hash = h.final();
        }
        self.logs.append(self.alloc, rec) catch unreachable;
    }

    fn accessAccount(ctx: ?*EvmcHostContext, addr: *const EvmcAddress) callconv(.c) EvmcAccessStatus {
        const self = fromCtx(ctx);
        const gop = self.warm_accounts.getOrPut(addr.bytes) catch unreachable;
        return if (gop.found_existing) .warm else .cold;
    }

    fn accessStorage(ctx: ?*EvmcHostContext, addr: *const EvmcAddress, key: *const EvmcBytes32) callconv(.c) EvmcAccessStatus {
        const self = fromCtx(ctx);
        const gop = self.warm_slots.getOrPut(.{ .addr = addr.bytes, .key = key.bytes }) catch unreachable;
        return if (gop.found_existing) .warm else .cold;
    }

    fn getTransient(ctx: ?*EvmcHostContext, addr: *const EvmcAddress, key: *const EvmcBytes32) callconv(.c) EvmcBytes32 {
        const self = fromCtx(ctx);
        return .{ .bytes = self.transient.get(.{ .addr = addr.bytes, .key = key.bytes }) orelse @splat(0) };
    }

    fn setTransient(ctx: ?*EvmcHostContext, addr: *const EvmcAddress, key: *const EvmcBytes32, val: *const EvmcBytes32) callconv(.c) void {
        const self = fromCtx(ctx);
        self.transient.put(.{ .addr = addr.bytes, .key = key.bytes }, val.bytes) catch unreachable;
    }

    const iface = EvmcHostInterface{
        .account_exists = accountExists,
        .get_storage = getStorage,
        .set_storage = setStorage,
        .get_balance = getBalance,
        .get_code_size = getCodeSize,
        .get_code_hash = getCodeHash,
        .copy_code = copyCode,
        .selfdestruct = selfdestruct,
        .call = call,
        .get_tx_context = getTxContext,
        .get_block_hash = getBlockHash,
        .emit_log = emitLog,
        .access_account = accessAccount,
        .access_storage = accessStorage,
        .get_transient_storage = getTransient,
        .set_transient_storage = setTransient,
    };
};

fn assertSameResult(label: []const u8, a: EvmcResult, b: EvmcResult, ha: ?*const Host, hb: ?*const Host) !void {
    if (a.status_code != b.status_code or a.gas_left != b.gas_left or a.gas_refund != b.gas_refund or a.output_size != b.output_size) {
        std.debug.print("DIFF MISMATCH [{s}]: base=(st={s} gas={d} ref={d} out={d}) cand=(st={s} gas={d} ref={d} out={d})\n", .{
            label, @tagName(a.status_code), a.gas_left, a.gas_refund, a.output_size, @tagName(b.status_code), b.gas_left, b.gas_refund, b.output_size,
        });
        return error.DifferentialMismatch;
    }
    if (a.output_size > 0) {
        const oa = a.output_data.?[0..a.output_size];
        const ob = b.output_data.?[0..b.output_size];
        if (!std.mem.eql(u8, oa, ob)) {
            std.debug.print("DIFF OUTPUT MISMATCH [{s}]\n", .{label});
            return error.DifferentialMismatch;
        }
    }
    if (ha != null and hb != null) {
        const da = ha.?.stateDigest();
        const db = hb.?.stateDigest();
        if (da != db or ha.?.call_count != hb.?.call_count or ha.?.log_count != hb.?.log_count) {
            std.debug.print("DIFF HOST STATE MISMATCH [{s}]: digest {x} vs {x}, calls {d} vs {d}, logs {d} vs {d}\n", .{
                label, da, db, ha.?.call_count, hb.?.call_count, ha.?.log_count, hb.?.log_count,
            });
            return error.DifferentialMismatch;
        }
    }
}

fn releaseRes(r: *const EvmcResult) void {
    if (r.release) |rel| rel(r);
}

fn makeJitStorageCode(alloc: std.mem.Allocator, slots: u8) ![]u8 {
    // 32 iterations of SLOAD + ADD 1 + SSTORE, then return slot 0
    var buf = std.ArrayList(u8).empty;
    errdefer buf.deinit(alloc);
    for (0..slots) |i| {
        const k: u8 = @intCast(i);
        // PUSH1 k, SLOAD, PUSH1 1, ADD, PUSH1 k, SSTORE
        try buf.appendSlice(alloc, &.{ 0x60, k, 0x54, 0x60, 0x01, 0x01, 0x60, k, 0x55 });
    }
    // PUSH1 0, SLOAD, PUSH1 0, MSTORE, PUSH1 32, PUSH1 0, RETURN
    try buf.appendSlice(alloc, &.{ 0x60, 0x00, 0x54, 0x60, 0x00, 0x52, 0x60, 0x20, 0x60, 0x00, 0xF3 });
    return buf.toOwnedSlice(alloc);
}

fn makeJitContextCode(alloc: std.mem.Allocator) ![]u8 {
    // Runs BALANCE, SELFBALANCE, EXTCODESIZE, EXTCODEHASH, BLOCKHASH, BLOBHASH, TSTORE, TLOAD, LOG0..LOG4
    // Repeated 4 times so self-gas exceeds Tier 2 admission threshold quickly!
    var buf = std.ArrayList(u8).empty;
    errdefer buf.deinit(alloc);
    // Store 64 bytes in memory
    try buf.appendSlice(alloc, &.{
        0x60, 0xAA, 0x60, 0x00, 0x52,
        0x60, 0xBB, 0x60, 0x20, 0x52,
    });
    for (0..8) |i| {
        const k: u8 = @intCast(i);
        // BALANCE(0x02) + SELFBALANCE + EXTCODESIZE(0x02) + EXTCODEHASH(0x02) + BLOCKHASH(21999999) + BLOBHASH(0)
        try buf.appendSlice(alloc, &.{
            0x60, 0x02, 0x31, // BALANCE(0x02)
            0x47, 0x01, // + SELFBALANCE
            0x60, 0x02, 0x3B, 0x01, // + EXTCODESIZE(0x02)
            0x60, 0x02, 0x3F, 0x01, // + EXTCODEHASH(0x02)
            0x63, 0x01, 0x4F, 0xB1, 0x7F, 0x40, 0x01, // + BLOCKHASH(21999999)
            0x60, 0x00, 0x49, 0x01, // + BLOBHASH(0)
            0x60, k, 0x5D, // TSTORE(k, acc)
            0x60, k, 0x5C, // TLOAD(k)
            0x60, 0x00, 0x52, // MSTORE(0, val)
            // LOG2(offset=0, size=32, topic1=k, topic2=0x77)
            0x60, 0x77, 0x60,
            k,    0x60, 0x20,
            0x60, 0x00, 0xA2,
        });
    }
    // LOG0, LOG1, LOG3, LOG4 as well
    try buf.appendSlice(alloc, &.{
        0x60, 0x00, 0x60, 0x00, 0xA0, // empty LOG0
        0x60, 0x11, 0x60, 0x20, 0x60, 0x00, 0xA1, // LOG1
        0x60, 0x33, 0x60, 0x22, 0x60, 0x11, 0x60, 0x20, 0x60, 0x00, 0xA3, // LOG3
        0x60, 0x44, 0x60, 0x33, 0x60, 0x22, 0x60, 0x11, 0x60, 0x40, 0x60, 0x00, 0xA4, // LOG4
        0x60, 0x20, 0x60, 0x00, 0xF3, // RETURN(0, 32)
    });
    return buf.toOwnedSlice(alloc);
}

fn makeRecursiveCode(alloc: std.mem.Allocator) ![]u8 {
    // Calldata[0..32] = remaining depth N.
    // If N == 0: PUSH1 1, PUSH1 0, MSTORE, PUSH1 32, PUSH1 0, RETURN.
    // Else: SSTORE(N, N+100), MSTORE(0, N-1), CALL(gas=500000, addr=ADDRESS, val=0, in=0..32, out=32..64),
    //       ret = MLOAD(32) + 1, MSTORE(0, ret), RETURN(0, 32).
    // Byte layout carefully verified!
    var b = std.ArrayList(u8).empty;
    errdefer b.deinit(alloc);
    // 0: PUSH1 0, CALLDATALOAD (3 bytes: 0..3)
    try b.appendSlice(alloc, &.{ 0x60, 0x00, 0x35 });
    // 3: DUP1, PUSH1 <base_pc>, JUMPI? Easier: ISZERO -> jump to leaf!
    // 3: DUP1, ISZERO, PUSH1 0x36 (54), JUMPI (5 bytes: 3..8)
    // Wait let's compute exact PCs by building with placeholders!
    try b.appendSlice(alloc, &.{ 0x80, 0x15, 0x60, 0x00, 0x57 });
    const leaf_patch_idx = b.items.len - 2;
    // Recursive branch: stack = [N]
    // SSTORE(slot=N, val=N+100): DUP1, PUSH1 100, ADD, DUP2, SSTORE
    try b.appendSlice(alloc, &.{ 0x80, 0x60, 0x64, 0x01, 0x81, 0x55 });
    // MSTORE(0, N-1): PUSH1 1, SWAP1, SUB, PUSH1 0, MSTORE
    try b.appendSlice(alloc, &.{ 0x60, 0x01, 0x90, 0x03, 0x60, 0x00, 0x52 });
    // CALL(gas=200000, addr=ADDRESS, value=0, inOff=0, inSz=32, outOff=32, outSz=32)
    // Stack bottom-to-top pushed in reverse: outSz, outOff, inSz, inOff, value, addr, gas
    try b.appendSlice(alloc, &.{
        0x60, 0x20, // outSz=32
        0x60, 0x20, // outOff=32
        0x60, 0x20, // inSz=32
        0x60, 0x00, // inOff=0
        0x60, 0x00, // value=0
        0x30, // ADDRESS
        0x62, 0x30, 0x00, 0x00, // gas=3145728
        0xF1, // CALL
        0x50, // POP success
        0x60, 0x20, 0x51, // MLOAD(32)
        0x60, 0x01, 0x01, // + 1
        0x60, 0x00, 0x52, // MSTORE(0)
        0x60, 0x20, 0x60, 0x00, 0xF3, // RETURN(0, 32)
    });
    const leaf_pc: u8 = @intCast(b.items.len);
    b.items[leaf_patch_idx] = leaf_pc;
    // JUMPDEST, POP, PUSH1 1, PUSH1 0, MSTORE, PUSH1 32, PUSH1 0, RETURN
    try b.appendSlice(alloc, &.{ 0x5B, 0x50, 0x60, 0x01, 0x60, 0x00, 0x52, 0x60, 0x20, 0x60, 0x00, 0xF3 });
    return b.toOwnedSlice(alloc);
}

fn makeRecursivePureCode(alloc: std.mem.Allocator) ![]u8 {
    // Same recursion without SSTORE, exercising nested workspace reuse + borrowed_dispatch!
    var b = std.ArrayList(u8).empty;
    errdefer b.deinit(alloc);
    try b.appendSlice(alloc, &.{ 0x60, 0x00, 0x35, 0x80, 0x15, 0x60, 0x00, 0x57 });
    const leaf_patch_idx = b.items.len - 2;
    try b.appendSlice(alloc, &.{
        0x60, 0x01, 0x90, 0x03, 0x60, 0x00, 0x52,
        0x60, 0x20, 0x60, 0x20, 0x60, 0x20, 0x60,
        0x00, 0x60, 0x00, 0x30, 0x62, 0x30, 0x00,
        0x00, 0xF1, 0x50, 0x60, 0x20, 0x51, 0x60,
        0x01, 0x01, 0x60, 0x00, 0x52, 0x60, 0x20,
        0x60, 0x00, 0xF3,
    });
    const leaf_pc: u8 = @intCast(b.items.len);
    b.items[leaf_patch_idx] = leaf_pc;
    try b.appendSlice(alloc, &.{ 0x5B, 0x50, 0x60, 0x01, 0x60, 0x00, 0x52, 0x60, 0x20, 0x60, 0x00, 0xF3 });
    return b.toOwnedSlice(alloc);
}

// A differential check alone cannot detect both engines restoring the same
// wrong value. Seed a nonzero slot and overwrite it twice in one child call.
fn checkTransientRollback(alloc: std.mem.Allocator, lib: LoadedLib) !u64 {
    var checks: u64 = 0;
    const target = addrTag(0x42);
    const slot = SlotKey{ .addr = target.bytes, .key = @splat(0) };
    const last = u64ToBytes32(0x22).bytes;
    for ([_]u8{ 0, 1, 2 }) |mode| {
        const vm = try lib.makeVm(mode, true, true);
        defer vm.destroy(vm);
        var host = Host.init(alloc, vm, .osaka, mode != 0);
        defer host.deinit();
        var code = [_]u8{
            0x60, 0x11, 0x5f, 0x5d, // TSTORE(0, 0x11)
            0x60, 0x22, 0x5f, 0x5d, // TSTORE(0, 0x22)
            0x5f, 0x5c, 0x5f, 0x52, // MSTORE(0, TLOAD(0))
            0x60, 0x20, 0x5f, 0xf3, // RETURN or REVERT
        };
        try host.codes.put(target.bytes, &code);
        for (0..3) |iteration| {
            for ([_]EvmcStatusCode{ .success, .revert, .out_of_gas, .static_mode_violation }) |expected| {
                host.clearTx();
                const seed = u64ToBytes32(0xabcdef + iteration).bytes;
                try host.transient.put(slot, seed);
                code[code.len - 1] = if (expected == .revert) 0xfd else 0xf3;
                const msg = EvmcMessage{
                    .depth = 1,
                    .recipient = target,
                    .code_address = target,
                    .flags = if (expected == .static_mode_violation) EVMC_STATIC else 0,
                    // Two writes cost 210 gas. The next PUSH0 cannot fit.
                    .gas = if (expected == .out_of_gas) 210 else 1000,
                };
                // Only the journaled modes delegate rollback to the host.
                const result = if (host.host_journal)
                    Host.call(@ptrCast(&host), &msg)
                else
                    vm.execute(vm, &Host.iface, @ptrCast(&host), .osaka, &msg, &code, code.len);
                defer releaseRes(&result);
                if (result.status_code != expected or result.gas_refund != 0) return error.BadTransientExit;
                if (expected == .success or expected == .revert) {
                    const output = result.output_data orelse return error.MissingTransientOutput;
                    if (result.gas_left != 675 or result.output_size != 32 or !std.mem.eql(u8, output[0..32], &last))
                        return error.BadTransientOutput;
                } else if (result.gas_left != 0 or result.output_size != 0) return error.BadTransientFailure;
                const actual = host.transient.get(slot) orelse return error.MissingTransientSlot;
                const want = if (expected == .success) last else seed;
                if (host.transient.count() != 1 or !std.mem.eql(u8, &actual, &want)) return error.BadTransientRollback;
                checks += 1;
            }
        }
    }
    return checks;
}

fn runDifferential(alloc: std.mem.Allocator, base: LoadedLib, cand: LoadedLib) !u64 {
    var checks: u64 = 0;

    // STOP must return all gas even with nonzero value or unreachable
    // invalid instructions. Include the bytecode admission boundary.
    for ([_]u8{ 1, 2 }) |wb_mode| {
        const v_a = try base.makeVm(wb_mode, true, true);
        defer v_a.destroy(v_a);
        const v_b = try cand.makeVm(wb_mode, true, true);
        defer v_b.destroy(v_b);
        var h_a = Host.init(alloc, v_a, .prague, true);
        defer h_a.deinit();
        var h_b = Host.init(alloc, v_b, .prague, true);
        defer h_b.deinit();
        var code: [257]u8 = @splat(0xfe);
        const start = checks;
        for ([_]usize{ 1, 2, 31, 32, 33, 255, 256, 257 }) |len| {
            for ([_]i64{ 0, 1, 100_000 }) |gas| {
                for ([_]EvmcCallKind{ .call, .delegatecall, .callcode }) |kind| {
                    code[0] = 0;
                    const msg = EvmcMessage{ .gas = gas, .kind = kind, .depth = 1, .recipient = addrTag(0x42), .value = u64ToBytes32(9) };
                    const ra = v_a.execute(v_a, &Host.iface, @ptrCast(&h_a), .prague, &msg, &code, len);
                    defer releaseRes(&ra);
                    const rb = v_b.execute(v_b, &Host.iface, @ptrCast(&h_b), .prague, &msg, &code, len);
                    defer releaseRes(&rb);
                    try assertSameResult("entry STOP", ra, rb, &h_a, &h_b);
                    if (rb.status_code != .success or rb.gas_left != gas or rb.gas_refund != 0 or rb.output_size != 0) return error.BadStop;
                    checks += 1;
                }
            }
            // Reuse the same address and input buffer after mutating byte zero.
            code[0] = 0xfe;
            const bad = EvmcMessage{ .gas = 100_000, .depth = 1, .recipient = addrTag(0x42) };
            const ra = v_a.execute(v_a, &Host.iface, @ptrCast(&h_a), .prague, &bad, &code, len);
            defer releaseRes(&ra);
            const rb = v_b.execute(v_b, &Host.iface, @ptrCast(&h_b), .prague, &bad, &code, len);
            defer releaseRes(&rb);
            try assertSameResult("mutated STOP", ra, rb, &h_a, &h_b);
            if (rb.status_code == .success) return error.StaleStop;
            checks += 1;
        }
        var ta: TierStats = .{};
        var tb: TierStats = .{};
        _ = base.get_stats(v_a, &ta);
        _ = cand.get_stats(v_b, &tb);
        if (tb.interpreted_frames + tb.native_frames != checks - start or !std.meta.eql(ta, tb)) return error.StopCountMismatch;
        if (wb_mode == 2) {
            var wa: WbStats = .{};
            var wb: WbStats = .{};
            _ = base.wb_stats(v_a, &wa);
            _ = cand.wb_stats(v_b, &wb);
            if (wb.frames != checks - start or !std.meta.eql(wa, wb)) return error.StopWritebackMismatch;
        }
    }

    // 1. All 15 forks (Frontier .. Osaka): SLOAD/SSTORE/BALANCE/EXTCODESIZE/LOG + fork-gated opcodes + static violations + OOG
    const basic_sstore = [_]u8{
        0x60, 0x42, 0x60, 0x01, 0x55, // SSTORE(1, 0x42)
        0x60, 0x01, 0x54, // SLOAD(1)
        0x60, 0x02, 0x31, 0x01, // + BALANCE(0x02)
        0x60, 0x02, 0x3B, 0x01, // + EXTCODESIZE(0x02)
        0x60, 0x00, 0x52, // MSTORE(0)
        0x60, 0x20, 0x60, 0x00, 0xA0, // LOG0(0, 32)
        0x60, 0x20, 0x60, 0x00, 0xF3, // RETURN(0, 32)
    };
    const static_sstore = [_]u8{ 0x60, 0x01, 0x60, 0x00, 0x55, 0x00 };
    const static_log = [_]u8{ 0x60, 0x00, 0x60, 0x00, 0xA0, 0x00 };
    const static_tstore = [_]u8{ 0x60, 0x01, 0x60, 0x00, 0x5D, 0x00 };

    const all_revs = [_]EvmcRevision{
        .frontier,       .homestead,  .tangerine_whistle, .spurious_dragon, .byzantium,
        .constantinople, .petersburg, .istanbul,          .berlin,          .london,
        .paris,          .shanghai,   .cancun,            .prague,          .osaka,
    };

    for (all_revs) |rev| {
        for ([_]bool{ true, false }) |fusion| {
            for ([_]u8{ 0, 1 }) |wb_mode| {
                const v_a = try base.makeVm(wb_mode, fusion, true);
                defer v_a.destroy(v_a);
                const v_b = try cand.makeVm(wb_mode, fusion, true);
                defer v_b.destroy(v_b);
                var h_a = Host.init(alloc, v_a, rev, wb_mode >= 1);
                defer h_a.deinit();
                var h_b = Host.init(alloc, v_b, rev, wb_mode >= 1);
                defer h_b.deinit();

                try h_a.balances.put(addrTag(0x02).bytes, 987654);
                try h_b.balances.put(addrTag(0x02).bytes, 987654);
                try h_a.codes.put(addrTag(0x02).bytes, &.{ 0x60, 0x00, 0x00 });
                try h_b.codes.put(addrTag(0x02).bytes, &.{ 0x60, 0x00, 0x00 });

                // Repeat 4 times per fork so Tier 0 -> Tier 1 -> Tier 2 (if admitted) all run
                for (0..4) |rep| {
                    h_a.clearTx();
                    h_b.clearTx();
                    var msg = EvmcMessage{ .gas = 500_000, .recipient = addrTag(0x01), .sender = addrTag(0x99), .code_address = addrTag(0x01) };
                    if (rep == 3) msg.gas = 2300; // SSTORE sentry edge on Istanbul+
                    const ra = v_a.execute(v_a, &Host.iface, @ptrCast(&h_a), rev, &msg, &basic_sstore, basic_sstore.len);
                    defer releaseRes(&ra);
                    const rb = v_b.execute(v_b, &Host.iface, @ptrCast(&h_b), rev, &msg, &basic_sstore, basic_sstore.len);
                    defer releaseRes(&rb);
                    try assertSameResult("15fork_basic", ra, rb, &h_a, &h_b);
                    checks += 1;
                }

                // Static mode checks
                for ([_][]const u8{ &static_sstore, &static_log, &static_tstore }) |code| {
                    h_a.clearTx();
                    h_b.clearTx();
                    const msg = EvmcMessage{ .flags = EVMC_STATIC, .gas = 100_000, .recipient = addrTag(0x01), .sender = addrTag(0x99), .code_address = addrTag(0x01) };
                    const ra = v_a.execute(v_a, &Host.iface, @ptrCast(&h_a), rev, &msg, code.ptr, code.len);
                    defer releaseRes(&ra);
                    const rb = v_b.execute(v_b, &Host.iface, @ptrCast(&h_b), rev, &msg, code.ptr, code.len);
                    defer releaseRes(&rb);
                    try assertSameResult("15fork_static", ra, rb, &h_a, &h_b);
                    checks += 1;
                }
            }
        }
    }

    // 2. Hot Tier 2 JIT direct EVMC helpers differential check across writeback=0,1,2 & jit=1
    const jit_stor_code = try makeJitStorageCode(alloc, 32);
    defer alloc.free(jit_stor_code);
    const jit_ctx_code = try makeJitContextCode(alloc);
    defer alloc.free(jit_ctx_code);

    for ([_]u8{ 0, 1, 2 }) |wb_mode| {
        const v_a = try base.makeVm(wb_mode, true, true);
        defer v_a.destroy(v_a);
        const v_b = try cand.makeVm(wb_mode, true, true);
        defer v_b.destroy(v_b);
        var h_a = Host.init(alloc, v_a, .osaka, wb_mode >= 1);
        defer h_a.deinit();
        var h_b = Host.init(alloc, v_b, .osaka, wb_mode >= 1);
        defer h_b.deinit();

        try h_a.balances.put(addrTag(0x01).bytes, 555_555);
        try h_b.balances.put(addrTag(0x01).bytes, 555_555);
        try h_a.balances.put(addrTag(0x02).bytes, 777_777);
        try h_b.balances.put(addrTag(0x02).bytes, 777_777);
        try h_a.codes.put(addrTag(0x02).bytes, &.{ 0x60, 0x01, 0x60, 0x02, 0x01, 0x00 });
        try h_b.codes.put(addrTag(0x02).bytes, &.{ 0x60, 0x01, 0x60, 0x02, 0x01, 0x00 });

        // Run 12 calls of jit_stor_code + 12 calls of jit_ctx_code so both compile and run natively!
        for (0..12) |i| {
            h_a.clearTx();
            h_b.clearTx();
            var msg = EvmcMessage{ .gas = 5_000_000, .recipient = addrTag(0x01), .sender = addrTag(0x99), .code_address = addrTag(0x01) };
            // Test OOG edges on native JIT code (iterations 9, 10, 11)
            if (i == 9) msg.gas = 2305;
            if (i == 10) msg.gas = 25_000;
            if (i == 11) msg.flags = EVMC_STATIC;
            const ra = v_a.execute(v_a, &Host.iface, @ptrCast(&h_a), .osaka, &msg, jit_stor_code.ptr, jit_stor_code.len);
            defer releaseRes(&ra);
            const rb = v_b.execute(v_b, &Host.iface, @ptrCast(&h_b), .osaka, &msg, jit_stor_code.ptr, jit_stor_code.len);
            defer releaseRes(&rb);
            try assertSameResult("jit_storage", ra, rb, &h_a, &h_b);
            checks += 1;
        }
        for (0..12) |i| {
            h_a.clearTx();
            h_b.clearTx();
            var msg = EvmcMessage{ .gas = 5_000_000, .recipient = addrTag(0x01), .sender = addrTag(0x99), .code_address = addrTag(0x01) };
            if (i == 9) msg.gas = 15_000;
            if (i == 10) msg.gas = 3_000;
            if (i == 11) msg.flags = EVMC_STATIC;
            const ra = v_a.execute(v_a, &Host.iface, @ptrCast(&h_a), .osaka, &msg, jit_ctx_code.ptr, jit_ctx_code.len);
            defer releaseRes(&ra);
            const rb = v_b.execute(v_b, &Host.iface, @ptrCast(&h_b), .osaka, &msg, jit_ctx_code.ptr, jit_ctx_code.len);
            defer releaseRes(&rb);
            try assertSameResult("jit_context", ra, rb, &h_a, &h_b);
            checks += 1;
        }
        var ta: TierStats = .{};
        var tb: TierStats = .{};
        _ = base.get_stats(v_a, &ta);
        _ = cand.get_stats(v_b, &tb);
        if (ta.native_frames == 0 or tb.native_frames == 0 or ta.native_frames != tb.native_frames) {
            std.debug.print("JIT NATIVE COUNT MISMATCH (wb={d}): base={d} cand={d}\n", .{ wb_mode, ta.native_frames, tb.native_frames });
            return error.JitCountMismatch;
        }
        if (wb_mode == 2) {
            var wa: WbStats = .{};
            var wb: WbStats = .{};
            _ = base.wb_stats(v_a, &wa);
            _ = cand.wb_stats(v_b, &wb);
            if (wa.frames != wb.frames or wa.stores != wb.stores or wa.published != wb.published or wa.barriers != wb.barriers or wa.failures != wb.failures) {
                std.debug.print("WB STATS MISMATCH: base={any} cand={any}\n", .{ wa, wb });
                return error.WbStatsMismatch;
            }
        }
    }

    // 3. Nested & self-reentrant calls (depth up to 11 > pool limit 8!), plus cross-fork reentry, plus hostless
    const rec_code = try makeRecursiveCode(alloc);
    defer alloc.free(rec_code);
    for ([_]u8{ 0, 1, 2 }) |wb_mode| {
        const v_a = try base.makeVm(wb_mode, true, true);
        defer v_a.destroy(v_a);
        const v_b = try cand.makeVm(wb_mode, true, true);
        defer v_b.destroy(v_b);
        var h_a = Host.init(alloc, v_a, .osaka, wb_mode >= 1);
        defer h_a.deinit();
        var h_b = Host.init(alloc, v_b, .osaka, wb_mode >= 1);
        defer h_b.deinit();
        try h_a.codes.put(addrTag(0x10).bytes, rec_code);
        try h_b.codes.put(addrTag(0x10).bytes, rec_code);

        for ([_]u64{ 0, 1, 4, 8, 11 }) |depth| {
            h_a.clearTx();
            h_b.clearTx();
            const inp = u64ToBytes32(depth);
            const msg = EvmcMessage{
                .gas = 4_000_000,
                .recipient = addrTag(0x10),
                .sender = addrTag(0x99),
                .code_address = addrTag(0x10),
                .input_data = &inp.bytes,
                .input_size = 32,
            };
            const ra = v_a.execute(v_a, &Host.iface, @ptrCast(&h_a), .osaka, &msg, rec_code.ptr, rec_code.len);
            defer releaseRes(&ra);
            const rb = v_b.execute(v_b, &Host.iface, @ptrCast(&h_b), .osaka, &msg, rec_code.ptr, rec_code.len);
            defer releaseRes(&rb);
            try assertSameResult("nested_reentry", ra, rb, &h_a, &h_b);
            if (ra.status_code != .success or ra.output_size != 32 or ra.output_data.?[31] != @as(u8, @intCast(depth + 1))) {
                return error.UnexpectedNestedOutput;
            }
            checks += 1;
        }

        // Cross-fork reentry (outer .osaka -> child .london)
        h_a.cross_fork_child_rev = .london;
        h_b.cross_fork_child_rev = .london;
        h_a.clearTx();
        h_b.clearTx();
        const inp3 = u64ToBytes32(3);
        const cf_msg = EvmcMessage{
            .gas = 4_000_000,
            .recipient = addrTag(0x10),
            .sender = addrTag(0x99),
            .code_address = addrTag(0x10),
            .input_data = &inp3.bytes,
            .input_size = 32,
        };
        const cfa = v_a.execute(v_a, &Host.iface, @ptrCast(&h_a), .osaka, &cf_msg, rec_code.ptr, rec_code.len);
        defer releaseRes(&cfa);
        const cfb = v_b.execute(v_b, &Host.iface, @ptrCast(&h_b), .osaka, &cf_msg, rec_code.ptr, rec_code.len);
        defer releaseRes(&cfb);
        try assertSameResult("cross_fork_reentry", cfa, cfb, &h_a, &h_b);
        checks += 1;

        // Hostless execution on reused VM (must not leak prior host's block_info!)
        const env_code = [_]u8{
            0x43, 0x60, 0x00, 0x52, // NUMBER -> mem[0]
            0x46, 0x60, 0x20, 0x52, // CHAINID -> mem[32]
            0x48, 0x60, 0x40, 0x52, // BASEFEE -> mem[64]
            0x60, 0x60, 0x60, 0x00, 0xF3, // RETURN(0, 96)
        };
        const hl_msg = EvmcMessage{ .gas = 500_000, .recipient = addrTag(0x20), .sender = addrTag(0x99), .code_address = addrTag(0x20) };
        const hla = v_a.execute(v_a, null, null, .osaka, &hl_msg, &env_code, env_code.len);
        defer releaseRes(&hla);
        const hlb = v_b.execute(v_b, null, null, .osaka, &hl_msg, &env_code, env_code.len);
        defer releaseRes(&hlb);
        try assertSameResult("hostless_after_hosted", hla, hlb, null, null);
        checks += 1;
    }

    // 4. Large memory (>256 KiB arena trim) + large output (>4 KiB return_buffer trim) + CREATE/0xEF + follow-up
    {
        const v_a = try base.makeVm(1, true, true);
        defer v_a.destroy(v_a);
        const v_b = try cand.makeVm(1, true, true);
        defer v_b.destroy(v_b);
        var h_a = Host.init(alloc, v_a, .osaka, true);
        defer h_a.deinit();
        var h_b = Host.init(alloc, v_b, .osaka, true);
        defer h_b.deinit();

        // Expand memory to 320 KiB and return 8 KiB
        const big_mem_code = [_]u8{
            0x60, 0x77, 0x62, 0x04, 0xFF, 0xE0, 0x52, // MSTORE(0x4FFE0, 0x77) -> 320 KiB
            0x61, 0x20, 0x00, 0x60, 0x00, 0xF3, // RETURN(0, 8192)
        };
        const create_ef_code = [_]u8{
            0x60, 0xEF, 0x60, 0x00, 0x53, // MSTORE8(0, 0xEF)
            0x60, 0x01, 0x60, 0x00, 0xF3, // RETURN(0, 1)
        };
        const create_ok_code = [_]u8{
            0x60, 0x00, 0x60, 0x00, 0x53, // MSTORE8(0, 0x00)
            0x60, 0x01, 0x60, 0x00, 0xF3, // RETURN(0, 1)
        };
        const cases = [_]struct { kind: EvmcCallKind, code: []const u8, name: []const u8 }{
            .{ .kind = .call, .code = &big_mem_code, .name = "big_mem_out" },
            .{ .kind = .create, .code = &create_ef_code, .name = "create_0xef" },
            .{ .kind = .create2, .code = &create_ok_code, .name = "create2_ok" },
            .{ .kind = .call, .code = &basic_sstore, .name = "post_trim_followup" },
        };
        for (cases) |tc| {
            h_a.clearTx();
            h_b.clearTx();
            const msg = EvmcMessage{ .kind = tc.kind, .gas = 5_000_000, .recipient = addrTag(0x30), .sender = addrTag(0x99), .code_address = addrTag(0x30) };
            const ra = v_a.execute(v_a, &Host.iface, @ptrCast(&h_a), .osaka, &msg, tc.code.ptr, tc.code.len);
            defer releaseRes(&ra);
            const rb = v_b.execute(v_b, &Host.iface, @ptrCast(&h_b), .osaka, &msg, tc.code.ptr, tc.code.len);
            defer releaseRes(&rb);
            try assertSameResult(tc.name, ra, rb, &h_a, &h_b);
            checks += 1;
        }
    }

    // 5. 4-thread concurrent stress on shared candidate VM
    {
        const vm = try cand.makeVm(1, true, true);
        defer vm.destroy(vm);
        const Worker = struct {
            fn run(v: *EvmcVm, tid: usize, failed: *std.atomic.Value(u32)) void {
                const code = [_]u8{ 0x60, 0x2A, 0x60, 0x00, 0x52, 0x60, 0x20, 0x60, 0x00, 0xF3 };
                for (0..400) |i| {
                    var msg = EvmcMessage{ .gas = 100_000, .recipient = addrTag(@intCast(tid + 1)), .sender = addrTag(0x99), .code_address = addrTag(@intCast(tid + 1)) };
                    const rev: EvmcRevision = if ((i + tid) % 5 == 0) .london else .osaka;
                    const r = v.execute(v, null, null, rev, &msg, &code, code.len);
                    defer releaseRes(&r);
                    if (r.status_code != .success or r.output_size != 32 or r.output_data.?[31] != 0x2A) {
                        _ = failed.fetchAdd(1, .monotonic);
                        return;
                    }
                }
            }
        };
        var failed = std.atomic.Value(u32).init(0);
        var threads: [4]std.Thread = undefined;
        var started: usize = 0;
        errdefer for (threads[0..started]) |th| th.join();
        for (&threads, 0..) |*thread, t| {
            thread.* = try std.Thread.spawn(.{}, Worker.run, .{ vm, t, &failed });
            started += 1;
        }
        for (&threads) |*th| th.join();
        started = 0;
        if (failed.load(.monotonic) != 0) return error.ConcurrentStressFailed;
        checks += 1600;
    }

    // 6. Optional additive ABI v1 extensions (execute_into_v1 + fast_call_v1) vs standard EVMC v12 baseline
    if (cand.execute_into) |ei| {
        const v_a = try base.makeVm(2, true, true);
        defer v_a.destroy(v_a);
        const v_b = try cand.makeVm(2, true, true);
        defer v_b.destroy(v_b);
        if (cand.bind_fast_call) |bind_fc| {
            if (bind_fc(v_b, Host.fastCall) != 1) return error.BindFastCallFailed;
            // Locking host_journal=0 after binding fast_call must fail closed.
            if (v_b.set_option.?(v_b, "host_journal", "0") != .invalid_value) return error.FastCallLockFailed;
        }
        var h_a = Host.init(alloc, v_a, .osaka, true);
        defer h_a.deinit();
        var h_b = Host.init(alloc, v_b, .osaka, true);
        defer h_b.deinit();
        h_b.execute_into = ei;

        // 6a. Inline buffer fit (32B, 512B), overflow (513B, 8192B), revert inline/overflow, and invalid null+nonzero cap
        const ret_32 = [_]u8{ 0x60, 0xAB, 0x60, 0x00, 0x52, 0x60, 0x20, 0x60, 0x00, 0xF3 };
        const ret_512 = [_]u8{ 0x60, 0xCD, 0x61, 0x01, 0xE0, 0x52, 0x61, 0x02, 0x00, 0x60, 0x00, 0xF3 };
        const ret_513 = [_]u8{ 0x60, 0xEF, 0x61, 0x01, 0xE0, 0x52, 0x61, 0x02, 0x01, 0x60, 0x00, 0xF3 };
        const rev_32 = [_]u8{ 0x60, 0x55, 0x60, 0x00, 0x52, 0x60, 0x20, 0x60, 0x00, 0xFD };
        const rev_600 = [_]u8{ 0x60, 0x66, 0x61, 0x02, 0x00, 0x52, 0x61, 0x02, 0x58, 0x60, 0x00, 0xFD };
        const chainid_code = [_]u8{ 0x46, 0x60, 0x00, 0x52, 0x60, 0x20, 0x60, 0x00, 0xF3 };
        var big_chain: EvmcBytes32 = .{ .bytes = @splat(0) };
        big_chain.bytes[15] = 0x12;
        big_chain.bytes[31] = 0x34;
        h_a.chain_id_override = big_chain;
        h_b.chain_id_override = big_chain;

        const into_cases = [_]struct { name: []const u8, code: []const u8, expect_inline: bool }{
            .{ .name = "into_32", .code = &ret_32, .expect_inline = true },
            .{ .name = "into_512", .code = &ret_512, .expect_inline = true },
            .{ .name = "into_513", .code = &ret_513, .expect_inline = false },
            .{ .name = "into_rev32", .code = &rev_32, .expect_inline = true },
            .{ .name = "into_rev600", .code = &rev_600, .expect_inline = false },
            .{ .name = "into_big_chainid", .code = &chainid_code, .expect_inline = true },
        };
        var inline_buf: [512]u8 = undefined;
        for (into_cases) |tc| {
            h_a.clearTx();
            h_b.clearTx();
            const msg = EvmcMessage{ .gas = 500_000, .recipient = addrTag(0x40), .sender = addrTag(0x99), .code_address = addrTag(0x40) };
            const ra = v_a.execute(v_a, &Host.iface, @ptrCast(&h_a), .osaka, &msg, tc.code.ptr, tc.code.len);
            defer releaseRes(&ra);
            const rb = ei(v_b, &Host.iface, @ptrCast(&h_b), .osaka, &msg, tc.code.ptr, tc.code.len, &inline_buf, inline_buf.len);
            defer releaseRes(&rb);
            try assertSameResult(tc.name, ra, rb, &h_a, &h_b);
            if (tc.expect_inline) {
                if (rb.release != null or rb.output_data != &inline_buf) return error.ExpectedInlineOutput;
            } else {
                if (rb.release == null) return error.ExpectedOwnedOutput;
            }
            checks += 1;
        }
        // Null out_buf with non-zero out_cap must reject.
        const rej_msg = EvmcMessage{ .gas = 100_000, .recipient = addrTag(0x40), .sender = addrTag(0x99), .code_address = addrTag(0x40) };
        const rej = ei(v_b, &Host.iface, @ptrCast(&h_b), .osaka, &rej_msg, &ret_32, ret_32.len, null, 64);
        defer releaseRes(&rej);
        if (rej.status_code != .rejected) return error.ExpectedRejectedNullBuf;
        checks += 1;

        // 6b. Nested recursion + writeback + EIP-7702 delegate + revert + OOG through fast_call_v1 vs baseline execute
        try h_a.codes.put(addrTag(0x10).bytes, rec_code);
        try h_b.codes.put(addrTag(0x10).bytes, rec_code);
        for ([_]u64{ 0, 1, 4, 8, 16 }) |depth| {
            h_a.clearTx();
            h_b.clearTx();
            const inp = u64ToBytes32(depth);
            const msg = EvmcMessage{
                .gas = 4_000_000,
                .recipient = addrTag(0x10),
                .sender = addrTag(0x99),
                .code_address = addrTag(0x10),
                .input_data = &inp.bytes,
                .input_size = 32,
            };
            const ra = v_a.execute(v_a, &Host.iface, @ptrCast(&h_a), .osaka, &msg, rec_code.ptr, rec_code.len);
            defer releaseRes(&ra);
            const rb = ei(v_b, &Host.iface, @ptrCast(&h_b), .osaka, &msg, rec_code.ptr, rec_code.len, &inline_buf, inline_buf.len);
            defer releaseRes(&rb);
            try assertSameResult("fast_call_nested", ra, rb, &h_a, &h_b);
            if (rb.release != null or rb.output_data != &inline_buf) return error.ExpectedInlineOutput;
            checks += 1;
        }
        // EIP-7702 delegation: 0x50 delegates to 0x51 (SSTORE + RETURN), called twice (cold then warm)
        var del_designator: [23]u8 = @splat(0);
        del_designator[0] = 0xef;
        del_designator[1] = 0x01;
        del_designator[2] = 0x00;
        del_designator[22] = 0x51;
        const del_impl = [_]u8{
            0x60, 0x01, 0x54, 0x60, 0x01, 0x01, 0x60, 0x01, 0x55, // SSTORE(1, SLOAD(1)+1)
            0x60, 0x01, 0x54, 0x60, 0x00, 0x52, 0x60, 0x20, 0x60, 0x00, 0xF3,
        };
        const del_caller = [_]u8{
            // Two calls to 0x50: first cold (target+delegate), second warm
            0x60, 0x20, 0x60, 0x00, 0x60, 0x00, 0x60, 0x00, 0x60, 0x00, 0x60, 0x50, 0x62, 0x05, 0x00, 0x00, 0xF1, 0x50,
            0x60, 0x20, 0x60, 0x00, 0x60, 0x00, 0x60, 0x00, 0x60, 0x00, 0x60, 0x50, 0x62, 0x05, 0x00, 0x00, 0xF1, 0x50,
            0x60, 0x20, 0x60, 0x00, 0xF3,
        };
        try h_a.codes.put(addrTag(0x50).bytes, &del_designator);
        try h_b.codes.put(addrTag(0x50).bytes, &del_designator);
        try h_a.codes.put(addrTag(0x51).bytes, &del_impl);
        try h_b.codes.put(addrTag(0x51).bytes, &del_impl);
        for ([_]i64{ 500_000, 4_000, 1_500 }) |g| {
            h_a.clearTx();
            h_b.clearTx();
            const msg = EvmcMessage{ .gas = g, .recipient = addrTag(0x4F), .sender = addrTag(0x99), .code_address = addrTag(0x4F) };
            const ra = v_a.execute(v_a, &Host.iface, @ptrCast(&h_a), .osaka, &msg, &del_caller, del_caller.len);
            defer releaseRes(&ra);
            const rb = ei(v_b, &Host.iface, @ptrCast(&h_b), .osaka, &msg, &del_caller, del_caller.len, &inline_buf, inline_buf.len);
            defer releaseRes(&rb);
            try assertSameResult("fast_call_eip7702", ra, rb, &h_a, &h_b);
            checks += 1;
        }
    }

    return checks;
}

const BenchRes = struct { ns_per_frame: f64, native: u64, frames: u64, sig: u64 };

fn monoNs() u64 {
    var ts: std.c.timespec = undefined;
    _ = std.c.clock_gettime(std.c.CLOCK.MONOTONIC, &ts);
    return @as(u64, @intCast(ts.sec)) * 1_000_000_000 + @as(u64, @intCast(ts.nsec));
}

const BenchKind = enum { nested_8, jit_sload_sstore, jit_context_ops };

fn benchCase(alloc: std.mem.Allocator, lib: LoadedLib, kind: BenchKind) !BenchRes {
    const wb_mode: u8 = if (kind == .jit_sload_sstore) 2 else 1;
    const vm = try lib.makeVm(wb_mode, true, true);
    defer vm.destroy(vm);
    var h = Host.init(alloc, vm, .osaka, true);
    defer h.deinit();

    var code: []u8 = undefined;
    var outer_iters: usize = 0;
    var frames_per_iter: u64 = 1;
    var input_word = u64ToBytes32(0);

    switch (kind) {
        .nested_8 => {
            code = try makeRecursivePureCode(alloc);
            try h.codes.put(addrTag(0x10).bytes, code);
            input_word = u64ToBytes32(7); // depth 0..7 = 8 frames per outer call
            outer_iters = 1500;
            frames_per_iter = 8;
        },
        .jit_sload_sstore => {
            code = try makeJitStorageCode(alloc, 32);
            outer_iters = 1500;
            frames_per_iter = 1;
        },
        .jit_context_ops => {
            code = try makeJitContextCode(alloc);
            try h.balances.put(addrTag(0x01).bytes, 555_555);
            try h.balances.put(addrTag(0x02).bytes, 777_777);
            try h.codes.put(addrTag(0x02).bytes, &.{ 0x60, 0x01, 0x60, 0x02, 0x01, 0x00 });
            outer_iters = 1500;
            frames_per_iter = 1;
        },
    }
    defer alloc.free(code);

    const msg = EvmcMessage{
        .gas = 5_000_000,
        .recipient = addrTag(if (kind == .nested_8) 0x10 else 0x01),
        .sender = addrTag(0x99),
        .code_address = addrTag(if (kind == .nested_8) 0x10 else 0x01),
        .input_data = if (kind == .nested_8) &input_word.bytes else null,
        .input_size = if (kind == .nested_8) 32 else 0,
    };

    var sig: u64 = 0;
    const t0 = monoNs();
    for (0..outer_iters) |_| {
        h.clearTx();
        const r = vm.execute(vm, &Host.iface, @ptrCast(&h), .osaka, &msg, code.ptr, code.len);
        defer releaseRes(&r);
        if (r.status_code != .success) return error.BenchExecFailed;
        sig = sig *% 31 +% @as(u64, @intCast(r.gas_left)) +% 13 *% @as(u64, @intCast(r.gas_refund));
    }
    const elapsed_ns = monoNs() - t0;
    var ts: TierStats = .{};
    _ = lib.get_stats(vm, &ts);
    const total_frames = outer_iters * frames_per_iter;
    return .{
        .ns_per_frame = @as(f64, @floatFromInt(elapsed_ns)) / @as(f64, @floatFromInt(total_frames)),
        .native = ts.native_frames,
        .frames = ts.native_frames + ts.interpreted_frames,
        .sig = sig,
    };
}

pub fn main(init: std.process.Init) !void {
    const alloc = std.heap.c_allocator;
    const args = try init.minimal.args.toSlice(alloc);
    defer alloc.free(args);
    if (args.len < 3) return error.MissingArgs;
    const base = try LoadedLib.open(args[1].ptr);
    const cand = try LoadedLib.open(args[2].ptr);

    if (base.handle == cand.handle) return error.IdenticalLibraries;
    const rollback_checks = try checkTransientRollback(alloc, base) + try checkTransientRollback(alloc, cand);
    std.debug.print("TRANSIENT_PASS checks={d}\n", .{rollback_checks});
    const checks = try runDifferential(alloc, base, cand);
    std.debug.print("DIFF_PASS checks={d}\n", .{checks});

    const kinds = [_]struct { name: []const u8, k: BenchKind }{
        .{ .name = "nested_8", .k = .nested_8 },
        .{ .name = "jit_sload_sstore", .k = .jit_sload_sstore },
        .{ .name = "jit_context_ops", .k = .jit_context_ops },
    };
    const pairs: usize = 8;
    for (kinds) |item| {
        var base_ns: [pairs]f64 = undefined;
        var cand_ns: [pairs]f64 = undefined;
        var last_b: BenchRes = undefined;
        var last_c: BenchRes = undefined;
        for (0..pairs) |p| {
            if (p % 2 == 0) {
                last_b = try benchCase(alloc, base, item.k);
                last_c = try benchCase(alloc, cand, item.k);
            } else {
                last_c = try benchCase(alloc, cand, item.k);
                last_b = try benchCase(alloc, base, item.k);
            }
            if (last_b.sig != last_c.sig or last_b.frames != last_c.frames or last_b.native != last_c.native) {
                std.debug.print("BENCH SIG MISMATCH {s}: {any} vs {any}\n", .{ item.name, last_b, last_c });
                return error.BenchSigMismatch;
            }
            base_ns[p] = last_b.ns_per_frame;
            cand_ns[p] = last_c.ns_per_frame;
        }
        std.mem.sort(f64, &base_ns, {}, std.sort.asc(f64));
        std.mem.sort(f64, &cand_ns, {}, std.sort.asc(f64));
        const b_med = (base_ns[pairs / 2 - 1] + base_ns[pairs / 2]) / 2;
        const c_med = (cand_ns[pairs / 2 - 1] + cand_ns[pairs / 2]) / 2;
        const pct = (c_med - b_med) / b_med * 100.0;
        std.debug.print("BENCH {s}: base_med={d:.1}ns/f cand_med={d:.1}ns/f delta={d:.1}% speedup={d:.2}x frames={d} native_b={d} native_c={d}\n", .{
            item.name, b_med, c_med, pct, b_med / c_med, last_c.frames, last_b.native, last_c.native,
        });
    }
}
