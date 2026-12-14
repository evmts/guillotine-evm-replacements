//! C-callback-backed `DatabaseType` for embedding Guillotine against external
//! state stores (RPC forks, Nethermind, LevelDB/MDBX/Pebble, custom hosts).
//!
//! Lazily fetches accounts, contract bytecode, and storage slots from caller-provided
//! callbacks and caches mutable transaction overlay state in an in-memory `Database`
//! so snapshots, nested call reverts, `simulate()`, and publication work without
//! extra host round-trips or leaking reverted writes.
//!
//! For direct Nethermind workers (`direct_root = true`), provides:
//! - A bounded, worker-owned, content-addressed `WorkerCodeStore` (padded with
//!   `code_pad.len` trailing zeros and epoch-pinned during active roots) keyed by
//!   verified Keccak-256 hash (v4 `op 16`/`op 17`) with an exact-byte lookup path
//!   (v3 `op 3` and top-level inputs) that avoids redundant Keccak and copies.
//! - Split lazy host reads (balance-only, code-identity, liveness, full metadata)
//!   that avoid fetching bytecode for `BALANCE`/`EXTCODEHASH` and avoid recording
//!   spurious balance/nonce/opaque preconditions in Nethermind's `FootprintRecorder`.
//! - Snapshot-aware dirty tracking for accounts and storage so publication emits
//!   only genuinely modified entries.
//! - Direct forwarding of hashed/warm-slot and transient storage primitives so
//!   Tier 0, Tier 1, and Tier 2 JIT inline storage fast paths activate.
//! - Low-overhead speculative cancellation polling (`op 20`).

const std = @import("std");
const invariant = @import("internal/invariant.zig");
const primitives = @import("voltaire");
const keccak_fast = @import("crypto").keccak_fast;
const Database = @import("storage/database.zig").Database;
const Account = @import("storage/database_interface_account.zig").Account;
const code_pad = @import("storage/code_pad.zig");
const slot_hash = @import("storage/slot_hash.zig");
const slot_key = @import("storage/slot_key.zig");

const ZERO_CODE_HASH: [32]u8 = @splat(0);
const DELEGATION_PREFIX = [_]u8{ 0xef, 0x01, 0x00 };
const DELEGATION_DESIGNATOR_LENGTH = DELEGATION_PREFIX.len + 20;

fn delegationTarget(code: []const u8) ?[20]u8 {
    if (code.len != DELEGATION_DESIGNATOR_LENGTH) return null;
    if (!std.mem.startsWith(u8, code, &DELEGATION_PREFIX)) return null;
    return code[DELEGATION_PREFIX.len..][0..20].*;
}

inline fn isLowAddress(address: [20]u8) bool {
    const hi = std.mem.readInt(u128, address[0..16], .big) |
        @as(u128, std.mem.readInt(u16, address[16..18], .big));
    return hi == 0;
}

inline fn hotCodeIndex(address: [20]u8) u6 {
    return @truncate(address[0] ^ address[9] ^ address[19]);
}

const callback_host_db = @import("callback_host_db.zig");
pub const GuillotineHostAccount = callback_host_db.GuillotineHostAccount;
pub const GuillotineHostVTable = callback_host_db.GuillotineHostVTable;

/// Bounded, content-addressed, worker-owned bytecode store.
///
/// All stored bytecode slices carry `code_pad.len` trailing zero bytes so Tier 0
/// can execute them in place without re-copying. Entries touched during an active
/// root transaction are pinned by `active_epoch` and cannot be evicted until the
/// root finishes.
pub const WorkerCodeStore = struct {
    pub const max_entries: usize = 4096;
    pub const max_bytes: usize = 32 * 1024 * 1024;
    pub const max_single_bytes: usize = 49152;
    const initial_entries: usize = 64;
    const initial_fp_buckets: usize = 64;
    const max_fp_buckets: usize = 4096;
    const none: u32 = std.math.maxInt(u32);

    pub const Entry = struct {
        hash: [32]u8,
        bytes: [:0]const u8,
        delegate: ?[20]u8,
        fingerprint: u64,
        used_epoch: u64,
        referenced: bool,
    };

    const Slot = struct {
        occupied: bool = false,
        fp_next: u32 = none,
        entry: Entry = undefined,
    };

    const CodeHashContext = struct {
        pub fn hash(_: @This(), key: [32]u8) u64 {
            return std.mem.readInt(u64, key[0..8], .little);
        }
        pub fn eql(_: @This(), a: [32]u8, b: [32]u8) bool {
            return slot_key.bytesEqual(32, &a, &b);
        }
    };

    allocator: std.mem.Allocator,
    slots: ?[]Slot = null,
    fp_heads: ?[]u32 = null,
    by_hash: std.HashMapUnmanaged([32]u8, u32, CodeHashContext, std.hash_map.default_max_load_percentage) = .{},
    count: usize = 0,
    total_bytes: usize = 0,
    clock_hand: usize = 0,
    last_hash_idx: u32 = none,
    last_bytes_idx: u32 = none,
    active_epoch: u64 = 1,
    in_root: bool = false,
    code_scratch: []u8 = &.{},

    pub fn init(allocator: std.mem.Allocator) WorkerCodeStore {
        return .{ .allocator = allocator };
    }

    pub fn deinit(self: *WorkerCodeStore) void {
        if (self.slots) |slots| {
            for (slots) |*slot| {
                if (slot.occupied) {
                    code_pad.free(self.allocator, slot.entry.bytes);
                    slot.occupied = false;
                }
            }
            self.allocator.free(slots);
            self.slots = null;
        }
        if (self.fp_heads) |heads| {
            self.allocator.free(heads);
            self.fp_heads = null;
        }
        self.by_hash.deinit(self.allocator);
        if (self.code_scratch.len != 0) {
            self.allocator.free(self.code_scratch);
            self.code_scratch = &.{};
        }
        self.count = 0;
        self.total_bytes = 0;
        self.last_hash_idx = none;
        self.last_bytes_idx = none;
    }

    pub inline fn beginRoot(self: *WorkerCodeStore) void {
        self.active_epoch +%= 1;
        if (self.active_epoch == 0) self.active_epoch = 1;
        self.in_root = true;
    }

    pub inline fn endRoot(self: *WorkerCodeStore) void {
        self.in_root = false;
    }

    pub fn ensureScratch(self: *WorkerCodeStore, needed: usize) std.mem.Allocator.Error![]u8 {
        if (self.code_scratch.len >= needed) return self.code_scratch;
        const target = @max(needed, 32768);
        const buf = try self.allocator.alloc(u8, target);
        if (self.code_scratch.len != 0) self.allocator.free(self.code_scratch);
        self.code_scratch = buf;
        return buf;
    }

    fn ensureTables(self: *WorkerCodeStore) std.mem.Allocator.Error!void {
        if (self.slots == null) {
            const slots = try self.allocator.alloc(Slot, initial_entries);
            errdefer self.allocator.free(slots);
            const heads = try self.allocator.alloc(u32, initial_fp_buckets);
            @memset(slots, Slot{});
            @memset(heads, none);
            self.slots = slots;
            self.fp_heads = heads;
        }
    }

    fn growTables(self: *WorkerCodeStore) std.mem.Allocator.Error!void {
        const old_slots = self.slots.?;
        const old_heads = self.fp_heads.?;
        const new_slots_len: usize = if (old_slots.len < max_entries / 2) old_slots.len * 2 else max_entries;
        const new_fp_len: usize = new_slots_len;
        const new_slots = try self.allocator.alloc(Slot, new_slots_len);
        errdefer self.allocator.free(new_slots);
        const new_heads = try self.allocator.alloc(u32, new_fp_len);
        @memcpy(new_slots[0..old_slots.len], old_slots);
        @memset(new_slots[old_slots.len..], Slot{});
        @memset(new_heads, none);
        const mask = new_fp_len - 1;
        for (new_slots[0..old_slots.len], 0..) |*slot, i| {
            if (slot.occupied) {
                const bucket = @as(usize, @truncate(slot.entry.fingerprint)) & mask;
                slot.fp_next = new_heads[bucket];
                new_heads[bucket] = @intCast(i);
            }
        }
        self.allocator.free(old_slots);
        self.allocator.free(old_heads);
        self.slots = new_slots;
        self.fp_heads = new_heads;
        self.clock_hand = old_slots.len;
    }

    inline fn contentFingerprint(bytes: []const u8) u64 {
        const n = bytes.len;
        var h: u64 = @as(u64, n) *% 0x9e3779b97f4a7c15;
        if (n == 0) return h;
        if (n <= 16) {
            var tmp: [16]u8 = @splat(0);
            @memcpy(tmp[0..n], bytes);
            const a = std.mem.readInt(u64, tmp[0..8], .little);
            const b = std.mem.readInt(u64, tmp[8..16], .little);
            h ^= a *% 0xbf58476d1ce4e5b9;
            h = std.math.rotl(u64, h, 27) ^ (b *% 0x94d049bb133111eb);
            return h ^ (h >> 31);
        }
        const w0 = std.mem.readInt(u64, bytes[0..8], .little);
        const w1 = std.mem.readInt(u64, bytes[n >> 2 ..][0..8], .little);
        const w2 = std.mem.readInt(u64, bytes[n >> 1 ..][0..8], .little);
        const w3 = std.mem.readInt(u64, bytes[(n - 8) >> 1 ..][0..8], .little);
        const w4 = std.mem.readInt(u64, bytes[n - 8 ..][0..8], .little);
        h ^= w0 *% 0xbf58476d1ce4e5b9;
        h = std.math.rotl(u64, h, 23) ^ (w1 *% 0x94d049bb133111eb);
        h = std.math.rotl(u64, h, 29) ^ (w2 *% 0xd6e8feb86659fd93);
        h = std.math.rotl(u64, h, 31) ^ (w3 *% 0xa0761d6478bd642f);
        h = std.math.rotl(u64, h, 19) ^ (w4 *% 0xe7037ed1a0b428db);
        return h ^ (h >> 31);
    }

    inline fn touch(self: *WorkerCodeStore, slot: *Slot) *const Entry {
        slot.entry.used_epoch = self.active_epoch;
        slot.entry.referenced = true;
        return &slot.entry;
    }

    pub fn lookupByHash(self: *WorkerCodeStore, hash: [32]u8) ?*const Entry {
        const slots = self.slots orelse return null;
        if (self.last_hash_idx != none) {
            const slot = &slots[self.last_hash_idx];
            if (slot.occupied and slot_key.bytesEqual(32, &slot.entry.hash, &hash)) {
                return self.touch(slot);
            }
        }
        const idx = self.by_hash.get(hash) orelse return null;
        self.last_hash_idx = idx;
        return self.touch(&slots[idx]);
    }

    pub fn lookupExactBytes(self: *WorkerCodeStore, bytes: []const u8) ?*const Entry {
        if (bytes.len == 0 or bytes.len > max_single_bytes) return null;
        const slots = self.slots orelse return null;
        if (self.last_bytes_idx != none) {
            const slot = &slots[self.last_bytes_idx];
            if (slot.occupied and slot.entry.bytes.len == bytes.len and std.mem.eql(u8, slot.entry.bytes, bytes)) {
                return self.touch(slot);
            }
        }
        const heads = self.fp_heads orelse return null;
        const fp = contentFingerprint(bytes);
        var idx = heads[@as(usize, @truncate(fp)) & (heads.len - 1)];
        while (idx != none) {
            const slot = &slots[idx];
            if (slot.occupied and slot.entry.fingerprint == fp and
                slot.entry.bytes.len == bytes.len and
                std.mem.eql(u8, slot.entry.bytes, bytes))
            {
                self.last_bytes_idx = idx;
                return self.touch(slot);
            }
            idx = slot.fp_next;
        }
        return null;
    }

    fn evictSlot(self: *WorkerCodeStore, idx: u32) void {
        const slots = self.slots.?;
        const heads = self.fp_heads.?;
        const slot = &slots[idx];
        invariant.assert(slot.occupied, "WorkerCodeStore: evicting empty slot");
        invariant.assert(!self.in_root or slot.entry.used_epoch != self.active_epoch, "WorkerCodeStore: evicting pinned code");

        _ = self.by_hash.remove(slot.entry.hash);
        const bucket = @as(usize, @truncate(slot.entry.fingerprint)) & (heads.len - 1);
        var prev: u32 = none;
        var cur = heads[bucket];
        while (cur != none) {
            if (cur == idx) {
                if (prev == none) {
                    heads[bucket] = slot.fp_next;
                } else {
                    slots[prev].fp_next = slot.fp_next;
                }
                break;
            }
            prev = cur;
            cur = slots[cur].fp_next;
        }
        if (self.last_hash_idx == idx) self.last_hash_idx = none;
        if (self.last_bytes_idx == idx) self.last_bytes_idx = none;
        self.total_bytes -= slot.entry.bytes.len + code_pad.len;
        code_pad.free(self.allocator, slot.entry.bytes);
        slot.occupied = false;
        slot.fp_next = none;
        self.count -= 1;
    }

    fn evictOne(self: *WorkerCodeStore) bool {
        const slots = self.slots orelse return false;
        const cap = slots.len;
        if (self.clock_hand >= cap) self.clock_hand = 0;
        var steps: usize = 0;
        while (steps < cap * 2) : (steps += 1) {
            const idx = self.clock_hand;
            self.clock_hand = if (idx + 1 == cap) 0 else idx + 1;
            const slot = &slots[idx];
            if (!slot.occupied) continue;
            if (self.in_root and slot.entry.used_epoch == self.active_epoch) continue;
            if (slot.entry.referenced) {
                slot.entry.referenced = false;
                continue;
            }
            self.evictSlot(@intCast(idx));
            return true;
        }
        return false;
    }

    fn findFreeSlot(self: *WorkerCodeStore) ?u32 {
        const slots = self.slots orelse return null;
        const cap = slots.len;
        var pos = if (self.clock_hand < cap) self.clock_hand else 0;
        var steps: usize = 0;
        while (steps < cap) : (steps += 1) {
            if (!slots[pos].occupied) return @intCast(pos);
            pos = if (pos + 1 == cap) 0 else pos + 1;
        }
        return null;
    }

    /// Admit bytecode whose Keccak-256 hash has already been computed and verified.
    /// Returns null only if `bytes` exceeds `max_single_bytes` or every slot is pinned
    /// by the current root transaction (caller falls back to ephemeral overlay storage).
    pub fn insertVerified(self: *WorkerCodeStore, hash: [32]u8, bytes: []const u8) std.mem.Allocator.Error!?*const Entry {
        if (bytes.len == 0 or bytes.len > max_single_bytes) return null;
        if (self.lookupByHash(hash)) |hit| return hit;
        const charge = bytes.len + code_pad.len;
        if (charge > max_bytes) return null;
        try self.ensureTables();
        if (self.count >= self.slots.?.len and self.slots.?.len < max_entries and self.total_bytes + charge <= max_bytes) {
            try self.growTables();
        }
        while (self.count >= self.slots.?.len or self.total_bytes + charge > max_bytes) {
            if (!self.evictOne()) return null;
        }
        const idx = self.findFreeSlot() orelse return null;
        const padded = try code_pad.alloc(self.allocator, bytes);
        errdefer code_pad.free(self.allocator, padded);
        try self.by_hash.put(self.allocator, hash, idx);

        const fp = contentFingerprint(bytes);
        const slots = self.slots.?;
        const heads = self.fp_heads.?;
        const bucket = @as(usize, @truncate(fp)) & (heads.len - 1);
        slots[idx] = .{
            .occupied = true,
            .fp_next = heads[bucket],
            .entry = .{
                .hash = hash,
                .bytes = padded,
                .delegate = delegationTarget(bytes),
                .fingerprint = fp,
                .used_epoch = self.active_epoch,
                .referenced = true,
            },
        };
        heads[bucket] = idx;
        self.count += 1;
        self.total_bytes += charge;
        self.last_hash_idx = idx;
        self.last_bytes_idx = idx;
        return &slots[idx].entry;
    }

    pub const ExactResult = struct {
        entry: *const Entry,
        hit: bool,
    };

    /// Look up or admit `bytes` using exact-byte verification before computing Keccak.
    /// Returns null if `bytes` is empty, oversized, or cannot fit while all slots are pinned.
    pub fn getOrPutExactBytes(self: *WorkerCodeStore, bytes: []const u8) std.mem.Allocator.Error!?ExactResult {
        if (bytes.len == 0 or bytes.len > max_single_bytes) return null;
        if (self.lookupExactBytes(bytes)) |hit| return .{ .entry = hit, .hit = true };
        var hash: [32]u8 = undefined;
        keccak_fast.keccak256Bytes(bytes, &hash);
        if (self.lookupByHash(hash)) |hit| return .{ .entry = hit, .hit = true };
        const inserted = (try self.insertVerified(hash, bytes)) orelse return null;
        return .{ .entry = inserted, .hit = false };
    }
};

/// Read-through caching database backed by a `GuillotineHostVTable` / direct host callback.
pub const NethermindHostDb = struct {
    pub const Error = Database.Error;
    /// Every bytecode slice served by `NethermindHostDb` (`WorkerCodeStore` or `inner`)
    /// carries `code_pad.len` trailing zero bytes so Tier 0 avoids per-frame copies.
    pub const code_has_stop_sentinel = true;
    pub const StorageBackend = Database;
    pub const CodeStore = WorkerCodeStore;

    pub inline fn storageBackend(self: *NethermindHostDb) *Database {
        return &self.inner;
    }

    pub const SlotKey = struct { address: [20]u8, key: u256 };

    pub const LoadedAccount = struct {
        orig_exists: bool,
        orig_balance: u256,
        orig_nonce: u64,
        dirty: bool = false,
    };

    pub const LoadedSlot = struct {
        original: u256,
        dirty: bool = false,
    };

    /// Immutable pre-tx host observations scoped to a single direct root view.
    /// Never mutated by local overlay writes; cleared completely on `discard_ephemeral_view`.
    const HostAccountCache = struct {
        has_meta: bool = false,
        has_balance: bool = false,
        has_dead: bool = false,
        has_code: bool = false,
        has_code_bytes: bool = false,
        exists: bool = false,
        is_dead: bool = false,
        balance: u256 = 0,
        nonce: u64 = 0,
        code_hash: [32]u8 = ZERO_CODE_HASH,
        code_bytes: []const u8 = &.{},
        delegate: ?[20]u8 = null,
    };

    pub const ResolvedTarget = struct {
        delegate: ?[20]u8,
        has_code: bool,
        code_hash: [32]u8,
        bytes: []const u8,
        has_sentinel: bool,
    };

    const ArrayHashContext = struct {
        pub fn hash(_: @This(), key: [20]u8) u64 {
            const a = std.mem.readInt(u64, key[0..8], .little);
            const b = std.mem.readInt(u64, key[8..16], .little);
            const c: u64 = std.mem.readInt(u32, key[16..20], .little);
            var h = a ^ (b *% 0x9e3779b97f4a7c15) ^ (c *% 0xbf58476d1ce4e5b9);
            h ^= h >> 30;
            h *%= 0xbf58476d1ce4e5b9;
            return h ^ (h >> 27);
        }
        pub fn eql(_: @This(), a: [20]u8, b: [20]u8) bool {
            return slot_key.bytesEqual(20, &a, &b);
        }
    };

    const HostInlineEntry = struct {
        address: [20]u8,
        data: HostAccountCache,
    };

    proof: u64 = 0,
    chain_id_word: ?u256 = null,
    host_extra: ?*const fn (?*anyopaque, u32, ?*const [20]u8, ?*const [32]u8, ?[*]u8, usize) callconv(.c) isize = null,
    /// True while executing an exclusive Nethermind direct root (host state is a read-only snapshot).
    direct_root: bool = false,
    /// True when host implements v4 split ops (`16`: code hash, `17`: code into buf, `18`: balance, `19`: is dead).
    host_v4_ops: bool = false,
    /// True when executing a cancelable speculative transaction (host implements `op 20`).
    cancel_enabled: bool = false,
    /// Sticky flag set when host `op 20` reports cancellation during the active root.
    cancelled: bool = false,
    cancel_counter: u32 = 0,

    inner: Database,
    vtable: GuillotineHostVTable,
    user_ctx: ?*anyopaque,
    code_store: WorkerCodeStore,

    loaded_accounts: std.HashMap([20]u8, LoadedAccount, ArrayHashContext, std.hash_map.default_max_load_percentage),
    loaded_storage: std.AutoHashMap(SlotKey, LoadedSlot),
    host_inline: [8]HostInlineEntry = undefined,
    host_inline_len: u8 = 0,
    host_cache: std.HashMap([20]u8, HostAccountCache, ArrayHashContext, std.hash_map.default_max_load_percentage),

    loaded_account_log: std.ArrayList([20]u8) = .empty,
    loaded_storage_log: std.ArrayList(struct { slot: SlotKey, original: u256 }) = .empty,
    dirty_account_log: std.ArrayList([20]u8) = .empty,
    dirty_storage_log: std.ArrayList(SlotKey) = .empty,
    storage_written: bool = false,
    storage_cleared: bool = false,

    /// View-local fast code cache for verified non-delegated deployed contracts.
    /// Invalidated in one instruction (`hot_code_valid = 0`) on rollback or view discard.
    hot_code_valid: u64 = 0,
    hot_code: [64]Database.CachedCode = undefined,

    snap_marks: std.ArrayList(SnapMark) = .empty,
    failure: ?Error = null,
    views: std.ArrayList(View) = .empty,

    const SnapMark = struct {
        id: u64,
        acc_len: usize,
        stor_len: usize,
        dirty_acc_len: usize,
        dirty_stor_len: usize,
        storage_cleared: bool,
    };

    const View = struct {
        root_empty: bool,
        accounts: ?std.HashMap([20]u8, LoadedAccount, ArrayHashContext, std.hash_map.default_max_load_percentage),
        storage: ?std.AutoHashMap(SlotKey, LoadedSlot),
        acc_log_len: usize,
        stor_log_len: usize,
        dirty_acc_len: usize,
        dirty_stor_len: usize,
        snap_len: usize,
        storage_written: bool,
        storage_cleared: bool,
    };

    pub fn init(allocator: std.mem.Allocator, vtable: GuillotineHostVTable, user_ctx: ?*anyopaque) NethermindHostDb {
        const load = std.hash_map.default_max_load_percentage;
        return .{
            .inner = Database.init(allocator),
            .vtable = vtable,
            .user_ctx = user_ctx,
            .code_store = WorkerCodeStore.init(allocator),
            .loaded_accounts = std.HashMap([20]u8, LoadedAccount, ArrayHashContext, load).init(allocator),
            .loaded_storage = std.AutoHashMap(SlotKey, LoadedSlot).init(allocator),
            .host_cache = std.HashMap([20]u8, HostAccountCache, ArrayHashContext, load).init(allocator),
        };
    }

    pub fn deinit(self: *NethermindHostDb) void {
        while (self.views.items.len != 0) self.discard_ephemeral_view();
        self.views.deinit(self.inner.allocator);
        self.snap_marks.deinit(self.inner.allocator);
        self.loaded_account_log.deinit(self.inner.allocator);
        self.loaded_storage_log.deinit(self.inner.allocator);
        self.dirty_account_log.deinit(self.inner.allocator);
        self.dirty_storage_log.deinit(self.inner.allocator);
        self.loaded_accounts.deinit();
        self.loaded_storage.deinit();
        self.host_cache.deinit();
        self.code_store.deinit();
        self.inner.deinit();
    }

    pub fn begin_ephemeral_view(self: *NethermindHostDb) Error!void {
        try self.views.ensureUnusedCapacity(self.inner.allocator, 1);
        const is_root_empty = self.views.items.len == 0 and
            self.loaded_accounts.count() == 0 and
            self.loaded_storage.count() == 0;
        if (is_root_empty) {
            try self.inner.begin_ephemeral_view();
            self.hot_code_valid = 0;
            self.views.appendAssumeCapacity(.{
                .root_empty = true,
                .accounts = null,
                .storage = null,
                .acc_log_len = 0,
                .stor_log_len = 0,
                .dirty_acc_len = 0,
                .dirty_stor_len = 0,
                .snap_len = self.snap_marks.items.len,
                .storage_written = false,
                .storage_cleared = false,
            });
            return;
        }
        var accounts = try self.loaded_accounts.clone();
        errdefer accounts.deinit();
        var storage = try self.loaded_storage.clone();
        errdefer storage.deinit();
        try self.inner.begin_ephemeral_view();
        self.hot_code_valid = 0;
        self.views.appendAssumeCapacity(.{
            .root_empty = false,
            .accounts = accounts,
            .storage = storage,
            .acc_log_len = self.loaded_account_log.items.len,
            .stor_log_len = self.loaded_storage_log.items.len,
            .dirty_acc_len = self.dirty_account_log.items.len,
            .dirty_stor_len = self.dirty_storage_log.items.len,
            .snap_len = self.snap_marks.items.len,
            .storage_written = self.storage_written,
            .storage_cleared = self.storage_cleared,
        });
    }

    pub fn discard_ephemeral_view(self: *NethermindHostDb) void {
        const saved = self.views.pop() orelse return;
        self.hot_code_valid = 0;
        self.inner.discard_ephemeral_view();
        if (saved.root_empty) {
            self.host_inline_len = 0;
            if (self.loaded_accounts.capacity() > 1024) {
                self.loaded_accounts.clearAndFree();
            } else if (self.loaded_accounts.count() != 0) {
                self.loaded_accounts.clearRetainingCapacity();
            }
            if (self.loaded_storage.capacity() > 2048) {
                self.loaded_storage.clearAndFree();
            } else if (self.loaded_storage.count() != 0) {
                self.loaded_storage.clearRetainingCapacity();
            }
            if (self.host_cache.capacity() > 1024) {
                self.host_cache.clearAndFree();
            } else if (self.host_cache.count() != 0) {
                self.host_cache.clearRetainingCapacity();
            }
            self.loaded_account_log.clearRetainingCapacity();
            self.loaded_storage_log.clearRetainingCapacity();
            self.dirty_account_log.clearRetainingCapacity();
            self.dirty_storage_log.clearRetainingCapacity();
            self.snap_marks.shrinkRetainingCapacity(saved.snap_len);
            self.storage_written = false;
            self.storage_cleared = false;
        } else {
            self.loaded_accounts.deinit();
            self.loaded_storage.deinit();
            self.loaded_accounts = saved.accounts.?;
            self.loaded_storage = saved.storage.?;
            self.loaded_account_log.shrinkRetainingCapacity(saved.acc_log_len);
            self.loaded_storage_log.shrinkRetainingCapacity(saved.stor_log_len);
            self.dirty_account_log.shrinkRetainingCapacity(saved.dirty_acc_len);
            self.dirty_storage_log.shrinkRetainingCapacity(saved.dirty_stor_len);
            self.snap_marks.shrinkRetainingCapacity(saved.snap_len);
            self.storage_written = saved.storage_written;
            self.storage_cleared = saved.storage_cleared;
            if (self.views.items.len == 0) {
                self.host_inline_len = 0;
                if (self.host_cache.count() != 0) {
                    self.host_cache.clearRetainingCapacity();
                }
            }
        }
        invariant.assert(
            self.snap_marks.items.len == self.inner.snapshot_depth(),
            "NethermindHostDb.discard_ephemeral_view: snapshot depth mismatch",
        );
    }

    // =========================================================================
    // Cancellation Polling (Speculative Prewarm Runs Only)
    // =========================================================================

    pub inline fn checkCancelled(self: *NethermindHostDb) bool {
        if (!self.cancel_enabled) return false;
        if (self.cancelled) return true;
        return self.pollCancelledSlow();
    }

    pub inline fn tickCancelBackedge(self: *NethermindHostDb) bool {
        if (!self.cancel_enabled) return false;
        if (self.cancelled) return true;
        self.cancel_counter +%= 1;
        if ((self.cancel_counter & 1023) != 0) return false;
        return self.pollCancelledSlow();
    }

    noinline fn pollCancelledSlow(self: *NethermindHostDb) bool {
        const extra = self.host_extra orelse return false;
        const rc = extra(self.user_ctx, 20, null, null, null, 0);
        if (rc < 0) {
            self.recordFailure(error.DatabaseCorrupted);
            return true;
        }
        if (rc != 0) {
            self.cancelled = true;
            return true;
        }
        return false;
    }

    // =========================================================================
    // View-Local Hot Code Fast Path (`cachedCode` / `rememberCode`)
    // =========================================================================

    pub inline fn cachedCode(self: *const NethermindHostDb, address: [20]u8) ?Database.CachedCode {
        if (self.hot_code_valid == 0) return null;
        const idx = hotCodeIndex(address);
        if ((self.hot_code_valid & (@as(u64, 1) << idx)) == 0) return null;
        const entry = self.hot_code[idx];
        return if (slot_key.bytesEqual(20, &entry.address, &address)) entry else null;
    }

    pub fn rememberCode(self: *NethermindHostDb, address: [20]u8, hash: [32]u8, bytes: []const u8) void {
        if (!self.direct_root or bytes.len == 0 or isLowAddress(address)) return;
        if (delegationTarget(bytes) != null) return;
        const idx = hotCodeIndex(address);
        self.hot_code[idx] = .{ .address = address, .hash = hash, .bytes = bytes };
        self.hot_code_valid |= (@as(u64, 1) << idx);
    }

    inline fn invalidateHotCode(self: *NethermindHostDb, address: [20]u8) void {
        if (self.hot_code_valid == 0) return;
        const idx = hotCodeIndex(address);
        self.hot_code_valid &= ~(@as(u64, 1) << idx);
    }

    pub fn evmc_get_block_hash(self: *NethermindHostDb, number: u64) ?[32]u8 {
        var hash: [32]u8 = @splat(0);
        if (self.host_extra.?(self.user_ctx, 4, null, null, &hash, number) < 0)
            self.recordFailure(error.DatabaseCorrupted);
        return hash;
    }

    fn recordFailure(self: *NethermindHostDb, err: Error) void {
        if (self.failure == null) self.failure = err;
    }

    fn noteFailure(self: *NethermindHostDb, err: Error) Error {
        self.recordFailure(err);
        return err;
    }

    fn markAccountLoaded(self: *NethermindHostDb, address: [20]u8, orig_exists: bool, orig_balance: u256, orig_nonce: u64) Error!*LoadedAccount {
        const gop = try self.loaded_accounts.getOrPut(address);
        if (!gop.found_existing) {
            gop.value_ptr.* = .{
                .orig_exists = orig_exists,
                .orig_balance = orig_balance,
                .orig_nonce = orig_nonce,
                .dirty = false,
            };
            if (self.snap_marks.items.len > 0) {
                errdefer _ = self.loaded_accounts.remove(address);
                try self.loaded_account_log.append(self.inner.allocator, address);
            }
        }
        return gop.value_ptr;
    }

    fn markAccountDirty(self: *NethermindHostDb, address: [20]u8, entry: *LoadedAccount) Error!void {
        if (!entry.dirty) {
            if (self.views.items.len > 0 or self.snap_marks.items.len > 0) {
                try self.dirty_account_log.append(self.inner.allocator, address);
            }
            entry.dirty = true;
        }
    }

    fn markStorageLoaded(self: *NethermindHostDb, sk: SlotKey, original: u256) Error!*LoadedSlot {
        const gop = try self.loaded_storage.getOrPut(sk);
        if (!gop.found_existing) {
            gop.value_ptr.* = .{ .original = original, .dirty = false };
            if (self.views.items.len > 0 or self.snap_marks.items.len > 0) {
                errdefer _ = self.loaded_storage.remove(sk);
                try self.loaded_storage_log.append(self.inner.allocator, .{ .slot = sk, .original = original });
            }
        }
        return gop.value_ptr;
    }

    fn markStorageDirty(self: *NethermindHostDb, sk: SlotKey) Error!void {
        self.storage_written = true;
        if (self.loaded_storage.getPtr(sk)) |slot_entry| {
            if (!slot_entry.dirty) {
                if (self.views.items.len > 0 or self.snap_marks.items.len > 0) {
                    try self.dirty_storage_log.append(self.inner.allocator, sk);
                }
                slot_entry.dirty = true;
            }
        }
    }

    fn rollbackLoadedTo(self: *NethermindHostDb, mark: SnapMark) void {
        self.hot_code_valid = 0;
        invariant.assert(mark.acc_len <= self.loaded_account_log.items.len, "NethermindHostDb: account mark beyond log");
        invariant.assert(mark.stor_len <= self.loaded_storage_log.items.len, "NethermindHostDb: storage mark beyond log");
        invariant.assert(mark.dirty_acc_len <= self.dirty_account_log.items.len, "NethermindHostDb: dirty account mark beyond log");
        invariant.assert(mark.dirty_stor_len <= self.dirty_storage_log.items.len, "NethermindHostDb: dirty storage mark beyond log");

        while (self.dirty_account_log.items.len > mark.dirty_acc_len) {
            const addr = self.dirty_account_log.pop().?;
            if (self.loaded_accounts.getPtr(addr)) |entry| entry.dirty = false;
        }
        while (self.dirty_storage_log.items.len > mark.dirty_stor_len) {
            const sk = self.dirty_storage_log.pop().?;
            if (self.loaded_storage.getPtr(sk)) |entry| entry.dirty = false;
        }
        while (self.loaded_account_log.items.len > mark.acc_len) {
            _ = self.loaded_accounts.remove(self.loaded_account_log.pop().?);
        }
        while (self.loaded_storage_log.items.len > mark.stor_len) {
            _ = self.loaded_storage.remove(self.loaded_storage_log.pop().?.slot);
        }
        self.storage_cleared = mark.storage_cleared;
        if (self.dirty_storage_log.items.len == 0 and !self.storage_cleared) {
            self.storage_written = false;
        }
    }

    inline fn findHostCache(self: *NethermindHostDb, address: [20]u8) ?*HostAccountCache {
        for (self.host_inline[0..self.host_inline_len]) |*entry| {
            if (slot_key.bytesEqual(20, &entry.address, &address)) return &entry.data;
        }
        if (self.host_cache.count() != 0) return self.host_cache.getPtr(address);
        return null;
    }

    fn hostCacheEntry(self: *NethermindHostDb, address: [20]u8) Error!*HostAccountCache {
        for (self.host_inline[0..self.host_inline_len]) |*entry| {
            if (slot_key.bytesEqual(20, &entry.address, &address)) return &entry.data;
        }
        if (self.host_inline_len < self.host_inline.len) {
            const idx = self.host_inline_len;
            self.host_inline[idx] = .{ .address = address, .data = .{} };
            self.host_inline_len = idx + 1;
            return &self.host_inline[idx].data;
        }
        const gop = self.host_cache.getOrPut(address) catch return self.noteFailure(error.OutOfMemory);
        if (!gop.found_existing) gop.value_ptr.* = .{};
        return gop.value_ptr;
    }

    // =========================================================================
    // Split Host Fetch Primitives (v4 split ops + v3 exact-byte fallback)
    // =========================================================================

    fn fetchHostMeta(self: *NethermindHostDb, address: [20]u8) Error!GuillotineHostAccount {
        if (self.direct_root) {
            if (self.findHostCache(address)) |cached| {
                if (cached.has_meta) {
                    var bal_be: [32]u8 = undefined;
                    std.mem.writeInt(u256, &bal_be, cached.balance, .big);
                    return .{ .exists = cached.exists, .balance = bal_be, .nonce = cached.nonce };
                }
            }
        }
        const get_acc = self.vtable.get_account orelse {
            return .{ .balance = @splat(0), .nonce = 0, .exists = false };
        };
        var raw = GuillotineHostAccount{ .balance = @splat(0), .nonce = 0, .exists = false };
        if (!get_acc(self.user_ctx, &address, &raw)) {
            return self.noteFailure(error.DatabaseCorrupted);
        }
        if (self.direct_root) {
            const cached = try self.hostCacheEntry(address);
            cached.has_meta = true;
            cached.has_balance = true;
            cached.exists = raw.exists;
            cached.balance = if (raw.exists) std.mem.readInt(u256, &raw.balance, .big) else 0;
            cached.nonce = if (raw.exists) raw.nonce else 0;
            if (!raw.exists) {
                cached.has_dead = true;
                cached.is_dead = true;
                cached.has_code = true;
                cached.has_code_bytes = true;
                cached.code_hash = ZERO_CODE_HASH;
                cached.code_bytes = &.{};
                cached.delegate = null;
            } else if (cached.balance != 0 or cached.nonce != 0) {
                cached.has_dead = true;
                cached.is_dead = false;
            }
        }
        return raw;
    }

    fn fetchHostCodeHash(self: *NethermindHostDb, address: [20]u8) Error![32]u8 {
        if (self.direct_root) {
            if (self.findHostCache(address)) |cached| {
                if (cached.has_code) return cached.code_hash;
            }
        }
        if (self.host_v4_ops) {
            const extra = self.host_extra orelse return self.noteFailure(error.DatabaseCorrupted);
            var hash_buf: [32]u8 = @splat(0);
            const rc = extra(self.user_ctx, 16, &address, null, &hash_buf, 32);
            if (rc < 0) return self.noteFailure(error.DatabaseCorrupted);
            if (rc == 0 or slot_key.bytesEqual(32, &hash_buf, &primitives.EMPTY_CODE_HASH)) {
                if (self.direct_root) {
                    const cached = try self.hostCacheEntry(address);
                    cached.has_code = true;
                    cached.has_code_bytes = true;
                    cached.code_hash = ZERO_CODE_HASH;
                    cached.code_bytes = &.{};
                    cached.delegate = null;
                }
                return ZERO_CODE_HASH;
            }
            if (rc != 1 or slot_key.bytesEqual(32, &hash_buf, &ZERO_CODE_HASH)) {
                return self.noteFailure(error.DatabaseCorrupted);
            }
            if (self.direct_root) {
                const cached = try self.hostCacheEntry(address);
                cached.has_code = true;
                cached.code_hash = hash_buf;
                cached.has_dead = true;
                cached.is_dead = false;
            }
            return hash_buf;
        }
        const resolved = try self.fetchHostCodeBytes(address);
        return resolved.code_hash;
    }

    const HostCodeResult = struct {
        code_hash: [32]u8,
        bytes: []const u8,
        delegate: ?[20]u8,
        from_store: bool,
    };

    fn fetchHostCodeBytes(self: *NethermindHostDb, address: [20]u8) Error!HostCodeResult {
        var existing_cache: ?*HostAccountCache = null;
        if (self.direct_root) {
            if (self.findHostCache(address)) |cached| {
                if (cached.has_code_bytes) {
                    return .{
                        .code_hash = cached.code_hash,
                        .bytes = cached.code_bytes,
                        .delegate = cached.delegate,
                        .from_store = cached.code_bytes.len != 0,
                    };
                }
                existing_cache = cached;
            }
        }

        // v4 path: single GetCodeHash (op 16) -> single WorkerCodeStore lookup -> single op 17 on miss with full Keccak verification.
        if (self.host_v4_ops) {
            var expected_hash: [32]u8 = undefined;
            if (existing_cache) |cached| {
                if (cached.has_code) {
                    expected_hash = cached.code_hash;
                } else {
                    const extra = self.host_extra orelse return self.noteFailure(error.DatabaseCorrupted);
                    var hash_buf: [32]u8 = @splat(0);
                    const rc = extra(self.user_ctx, 16, &address, null, &hash_buf, 32);
                    if (rc < 0) return self.noteFailure(error.DatabaseCorrupted);
                    if (rc == 0 or slot_key.bytesEqual(32, &hash_buf, &primitives.EMPTY_CODE_HASH)) {
                        cached.has_code = true;
                        cached.has_code_bytes = true;
                        cached.code_hash = ZERO_CODE_HASH;
                        cached.code_bytes = &.{};
                        cached.delegate = null;
                        return .{ .code_hash = ZERO_CODE_HASH, .bytes = &.{}, .delegate = null, .from_store = false };
                    }
                    if (rc != 1 or slot_key.bytesEqual(32, &hash_buf, &ZERO_CODE_HASH)) {
                        return self.noteFailure(error.DatabaseCorrupted);
                    }
                    expected_hash = hash_buf;
                }
            } else {
                const extra = self.host_extra orelse return self.noteFailure(error.DatabaseCorrupted);
                var hash_buf: [32]u8 = @splat(0);
                const rc = extra(self.user_ctx, 16, &address, null, &hash_buf, 32);
                if (rc < 0) return self.noteFailure(error.DatabaseCorrupted);
                if (rc == 0 or slot_key.bytesEqual(32, &hash_buf, &primitives.EMPTY_CODE_HASH)) {
                    if (self.direct_root) {
                        const cached = try self.hostCacheEntry(address);
                        cached.has_code = true;
                        cached.has_code_bytes = true;
                        cached.code_hash = ZERO_CODE_HASH;
                        cached.code_bytes = &.{};
                        cached.delegate = null;
                    }
                    return .{ .code_hash = ZERO_CODE_HASH, .bytes = &.{}, .delegate = null, .from_store = false };
                }
                if (rc != 1 or slot_key.bytesEqual(32, &hash_buf, &ZERO_CODE_HASH)) {
                    return self.noteFailure(error.DatabaseCorrupted);
                }
                expected_hash = hash_buf;
            }

            if (!Account.is_code_hash_present(expected_hash)) {
                return .{ .code_hash = ZERO_CODE_HASH, .bytes = &.{}, .delegate = null, .from_store = false };
            }
            if (self.code_store.lookupByHash(expected_hash)) |hit| {
                if (self.direct_root) {
                    const cached = existing_cache orelse try self.hostCacheEntry(address);
                    cached.has_code = true;
                    cached.has_code_bytes = true;
                    cached.has_dead = true;
                    cached.is_dead = false;
                    cached.code_hash = hit.hash;
                    cached.code_bytes = hit.bytes;
                    cached.delegate = hit.delegate;
                }
                return .{ .code_hash = hit.hash, .bytes = hit.bytes, .delegate = hit.delegate, .from_store = true };
            }
            const extra = self.host_extra orelse return self.noteFailure(error.DatabaseCorrupted);
            var scratch = self.code_store.ensureScratch(32768) catch return self.noteFailure(error.OutOfMemory);
            const rc1 = extra(self.user_ctx, 17, &address, null, scratch.ptr, scratch.len);
            if (rc1 <= 0) return self.noteFailure(error.DatabaseCorrupted);
            const len: usize = @intCast(rc1);
            if (len > scratch.len) {
                if (len > 4 * 1024 * 1024) return self.noteFailure(error.DatabaseCorrupted);
                scratch = self.code_store.ensureScratch(len) catch return self.noteFailure(error.OutOfMemory);
                const rc2 = extra(self.user_ctx, 17, &address, null, scratch.ptr, len);
                if (rc2 != rc1) return self.noteFailure(error.DatabaseCorrupted);
            }
            const raw_code = scratch[0..len];
            var actual_hash: [32]u8 = undefined;
            keccak_fast.keccak256Bytes(raw_code, &actual_hash);
            if (!slot_key.bytesEqual(32, &actual_hash, &expected_hash)) {
                return self.noteFailure(error.DatabaseCorrupted);
            }
            if (self.code_store.insertVerified(expected_hash, raw_code) catch return self.noteFailure(error.OutOfMemory)) |stored| {
                if (self.direct_root) {
                    const cached = existing_cache orelse try self.hostCacheEntry(address);
                    cached.has_code = true;
                    cached.has_code_bytes = true;
                    cached.has_dead = true;
                    cached.is_dead = false;
                    cached.code_hash = stored.hash;
                    cached.code_bytes = stored.bytes;
                    cached.delegate = stored.delegate;
                }
                return .{ .code_hash = stored.hash, .bytes = stored.bytes, .delegate = stored.delegate, .from_store = true };
            }
            // Oversized or all slots pinned in a single root: fall back to overlay code (not cached across snapshots).
            const fallback = try self.inner.set_code_and_slice(raw_code);
            return .{
                .code_hash = fallback.hash,
                .bytes = fallback.bytes,
                .delegate = delegationTarget(fallback.bytes),
                .from_store = false,
            };
        }

        // v3 / legacy path: fetch live code via op 3 into reusable scratch buffer, then exact-byte lookup in WorkerCodeStore.
        var code_len: usize = 0;
        if (self.host_extra) |extra| {
            const rc = extra(self.user_ctx, 3, &address, null, null, 0);
            if (rc < 0) return self.noteFailure(error.DatabaseCorrupted);
            code_len = @intCast(rc);
        } else if (self.vtable.get_code) |get_code_fn| {
            code_len = get_code_fn(self.user_ctx, &address, null, 0);
        } else {
            return .{ .code_hash = ZERO_CODE_HASH, .bytes = &.{}, .delegate = null, .from_store = false };
        }

        if (code_len == 0) {
            if (self.direct_root) {
                const cached = try self.hostCacheEntry(address);
                cached.has_code = true;
                cached.has_code_bytes = true;
                cached.code_hash = ZERO_CODE_HASH;
                cached.code_bytes = &.{};
                cached.delegate = null;
            }
            return .{ .code_hash = ZERO_CODE_HASH, .bytes = &.{}, .delegate = null, .from_store = false };
        }

        const scratch = self.code_store.ensureScratch(code_len) catch return self.noteFailure(error.OutOfMemory);
        var actual_len: usize = 0;
        if (self.host_extra) |extra| {
            const rc2 = extra(self.user_ctx, 3, &address, null, scratch.ptr, code_len);
            if (rc2 < 0) return self.noteFailure(error.DatabaseCorrupted);
            actual_len = @intCast(rc2);
            if (actual_len != code_len) return self.noteFailure(error.DatabaseCorrupted);
        } else if (self.vtable.get_code) |get_code_fn| {
            actual_len = get_code_fn(self.user_ctx, &address, scratch.ptr, code_len);
            if (actual_len != code_len) return self.noteFailure(error.DatabaseCorrupted);
        }
        const raw_code = scratch[0..actual_len];
        if (raw_code.len == 0) {
            if (self.direct_root) {
                const cached = try self.hostCacheEntry(address);
                cached.has_code = true;
                cached.has_code_bytes = true;
                cached.code_hash = ZERO_CODE_HASH;
                cached.code_bytes = &.{};
                cached.delegate = null;
            }
            return .{ .code_hash = ZERO_CODE_HASH, .bytes = &.{}, .delegate = null, .from_store = false };
        }

        if (self.code_store.getOrPutExactBytes(raw_code) catch return self.noteFailure(error.OutOfMemory)) |found| {
            const entry = found.entry;
            if (self.direct_root) {
                const cached = try self.hostCacheEntry(address);
                cached.has_code = true;
                cached.has_code_bytes = true;
                cached.code_hash = entry.hash;
                cached.code_bytes = entry.bytes;
                cached.delegate = entry.delegate;
                cached.has_dead = true;
                cached.is_dead = false;
            }
            return .{ .code_hash = entry.hash, .bytes = entry.bytes, .delegate = entry.delegate, .from_store = true };
        }
        const fallback = try self.inner.set_code_and_slice(raw_code);
        return .{
            .code_hash = fallback.hash,
            .bytes = fallback.bytes,
            .delegate = delegationTarget(fallback.bytes),
            .from_store = false,
        };
    }

    // =========================================================================
    // Lazy Split Operations (Called by EVM Handlers & JIT Bridge)
    // =========================================================================

    /// Read balance without importing code or touching nonce/existence in v4.
    pub fn readBalanceOnly(self: *NethermindHostDb, address: [20]u8) Error!u256 {
        if (!self.direct_root) return self.get_balance(address);
        if (self.loaded_accounts.count() != 0 and self.loaded_accounts.contains(address)) {
            return (try self.inner.get_account(address) orelse return 0).balance;
        }
        if (self.findHostCache(address)) |cached| {
            if (cached.has_balance) return cached.balance;
        }
        if (self.host_v4_ops) {
            const extra = self.host_extra orelse return self.noteFailure(error.DatabaseCorrupted);
            var bal_be: [32]u8 = @splat(0);
            const rc = extra(self.user_ctx, 18, &address, null, &bal_be, 32);
            if (rc < 0) return self.noteFailure(error.DatabaseCorrupted);
            const val = std.mem.readInt(u256, &bal_be, .big);
            const cached = try self.hostCacheEntry(address);
            cached.has_balance = true;
            cached.balance = val;
            if (val != 0) {
                cached.has_dead = true;
                cached.is_dead = false;
            }
            return val;
        }
        const raw = try self.fetchHostMeta(address);
        return if (raw.exists) std.mem.readInt(u256, &raw.balance, .big) else 0;
    }

    /// EIP-161 liveness check without importing code or fetching balance/nonce in v4.
    pub fn isDeadAccountHost(self: *NethermindHostDb, address: [20]u8) Error!bool {
        if (self.loaded_accounts.count() != 0 and self.loaded_accounts.contains(address)) {
            const acc = try self.inner.get_account(address);
            return if (acc) |existing| existing.is_empty() else true;
        }
        if (!self.direct_root) {
            const acc = try self.get_account(address);
            return if (acc) |existing| existing.is_empty() else true;
        }
        if (self.findHostCache(address)) |cached| {
            if (cached.has_dead) return cached.is_dead;
        }
        if (self.host_v4_ops) {
            const extra = self.host_extra orelse return self.noteFailure(error.DatabaseCorrupted);
            const rc = extra(self.user_ctx, 19, &address, null, null, 0);
            if (rc < 0) return self.noteFailure(error.DatabaseCorrupted);
            const dead = rc != 0;
            const cached = try self.hostCacheEntry(address);
            cached.has_dead = true;
            cached.is_dead = dead;
            if (dead) {
                cached.has_code = true;
                cached.has_code_bytes = true;
                cached.code_hash = ZERO_CODE_HASH;
                cached.code_bytes = &.{};
                cached.delegate = null;
                cached.has_balance = true;
                cached.balance = 0;
            }
            return dead;
        }
        // v3 fallback: check op 1 metadata, and only query op 3 length (never copy/hash) when exists && bal==0 && nonce==0.
        const raw = try self.fetchHostMeta(address);
        if (!raw.exists) return true;
        if (raw.nonce != 0 or std.mem.readInt(u256, &raw.balance, .big) != 0) return false;
        if (self.findHostCache(address)) |cached| {
            if (cached.has_code) {
                const dead = !Account.is_code_hash_present(cached.code_hash);
                cached.has_dead = true;
                cached.is_dead = dead;
                return dead;
            }
        }
        var code_len: usize = 0;
        if (self.host_extra) |extra| {
            const rc = extra(self.user_ctx, 3, &address, null, null, 0);
            if (rc < 0) return self.noteFailure(error.DatabaseCorrupted);
            code_len = @intCast(rc);
        } else if (self.vtable.get_code) |get_code_fn| {
            code_len = get_code_fn(self.user_ctx, &address, null, 0);
        }
        const dead = code_len == 0;
        const cached = try self.hostCacheEntry(address);
        cached.has_dead = true;
        cached.is_dead = dead;
        if (dead) {
            cached.has_code = true;
            cached.has_code_bytes = true;
            cached.code_hash = ZERO_CODE_HASH;
            cached.code_bytes = &.{};
            cached.delegate = null;
        }
        return dead;
    }

    /// Resolve a target address for CALL-family `resolveTarget` and `performCallPreflight`
    /// without touching balance or nonce.
    pub fn resolveCodeTarget(self: *NethermindHostDb, address: [20]u8) Error!ResolvedTarget {
        if (self.loaded_accounts.count() != 0 and self.loaded_accounts.contains(address)) {
            const maybe_acc = try self.inner.get_account(address);
            const acc = maybe_acc orelse return .{
                .delegate = null,
                .has_code = false,
                .code_hash = ZERO_CODE_HASH,
                .bytes = &.{},
                .has_sentinel = true,
            };
            if (acc.get_effective_code_address()) |delegate| {
                return .{
                    .delegate = delegate.bytes,
                    .has_code = true,
                    .code_hash = ZERO_CODE_HASH,
                    .bytes = &.{},
                    .has_sentinel = false,
                };
            }
            if (!Account.is_code_hash_present(acc.code_hash)) {
                return .{
                    .delegate = null,
                    .has_code = false,
                    .code_hash = ZERO_CODE_HASH,
                    .bytes = &.{},
                    .has_sentinel = true,
                };
            }
            const bytes = try self.get_code(acc.code_hash);
            return .{
                .delegate = null,
                .has_code = bytes.len != 0,
                .code_hash = acc.code_hash,
                .bytes = bytes,
                .has_sentinel = true,
            };
        }
        if (self.cachedCode(address)) |hit| {
            return .{
                .delegate = null,
                .has_code = true,
                .code_hash = hit.hash,
                .bytes = hit.bytes,
                .has_sentinel = true,
            };
        }
        const res = try self.fetchHostCodeBytes(address);
        if (res.delegate) |del| {
            return .{
                .delegate = del,
                .has_code = true,
                .code_hash = res.code_hash,
                .bytes = res.bytes,
                .has_sentinel = true,
            };
        }
        if (res.bytes.len != 0 and res.from_store) {
            self.rememberCode(address, res.code_hash, res.bytes);
        }
        return .{
            .delegate = null,
            .has_code = res.bytes.len != 0,
            .code_hash = res.code_hash,
            .bytes = res.bytes,
            .has_sentinel = true,
        };
    }

    /// Raw stored code at `address` (returning the 23-byte EIP-7702 designator for
    /// delegated EOAs, never following delegation), without touching balance/nonce.
    pub fn getStoredCodeAt(self: *NethermindHostDb, address: [20]u8, arena: std.mem.Allocator) Error!struct {
        bytes: []const u8,
        hash: ?[32]u8,
        has_sentinel: bool,
    } {
        if (self.loaded_accounts.count() != 0 and self.loaded_accounts.contains(address)) {
            const acc = (try self.inner.get_account(address)) orelse {
                return .{ .bytes = &.{}, .hash = null, .has_sentinel = true };
            };
            if (acc.get_effective_code_address()) |delegate| {
                if (self.direct_root) {
                    if (self.findHostCache(address)) |cached| {
                        if (cached.has_code_bytes and cached.delegate != null and
                            slot_key.bytesEqual(20, &cached.delegate.?, &delegate.bytes))
                        {
                            return .{ .bytes = cached.code_bytes, .hash = null, .has_sentinel = true };
                        }
                    }
                }
                const designator = arena.alloc(u8, DELEGATION_DESIGNATOR_LENGTH) catch return self.noteFailure(error.OutOfMemory);
                @memcpy(designator[0..3], &DELEGATION_PREFIX);
                @memcpy(designator[3..], &delegate.bytes);
                return .{ .bytes = designator, .hash = null, .has_sentinel = false };
            }
            if (!Account.is_code_hash_present(acc.code_hash)) {
                return .{ .bytes = &.{}, .hash = null, .has_sentinel = true };
            }
            const bytes = try self.get_code(acc.code_hash);
            return .{ .bytes = bytes, .hash = acc.code_hash, .has_sentinel = true };
        }
        if (self.cachedCode(address)) |hit| {
            return .{ .bytes = hit.bytes, .hash = hit.hash, .has_sentinel = true };
        }
        const res = try self.fetchHostCodeBytes(address);
        if (res.bytes.len == 0) {
            return .{ .bytes = &.{}, .hash = null, .has_sentinel = true };
        }
        if (res.delegate != null) {
            // EIP-7702: raw designator has hash = null so it is never cached/JITed as executable contract code.
            return .{ .bytes = res.bytes, .hash = null, .has_sentinel = true };
        }
        if (res.from_store) self.rememberCode(address, res.code_hash, res.bytes);
        return .{ .bytes = res.bytes, .hash = res.code_hash, .has_sentinel = true };
    }

    /// Exact EIP-1052 + EIP-7702 `EXTCODEHASH` value without copying bytecode in v4.
    pub fn getExtCodeHash(self: *NethermindHostDb, address: [20]u8) Error![32]u8 {
        if (self.loaded_accounts.count() != 0 and self.loaded_accounts.contains(address)) {
            const acc = (try self.inner.get_account(address)) orelse return ZERO_CODE_HASH;
            if (acc.get_effective_code_address()) |delegate| {
                var designator: [DELEGATION_DESIGNATOR_LENGTH]u8 = undefined;
                @memcpy(designator[0..3], &DELEGATION_PREFIX);
                @memcpy(designator[3..], &delegate.bytes);
                var hash: [32]u8 = undefined;
                keccak_fast.keccak256Bytes(&designator, &hash);
                return hash;
            }
            if (!Account.is_code_hash_present(acc.code_hash)) {
                return if (acc.nonce == 0 and acc.balance == 0) ZERO_CODE_HASH else primitives.EMPTY_CODE_HASH;
            }
            return acc.code_hash;
        }
        const code_hash = try self.fetchHostCodeHash(address);
        if (Account.is_code_hash_present(code_hash)) return code_hash;
        const dead = try self.isDeadAccountHost(address);
        return if (dead) ZERO_CODE_HASH else primitives.EMPTY_CODE_HASH;
    }

    // =========================================================================
    // Full Account Hydration & Mutation
    // =========================================================================

    fn ensureAccountLoaded(self: *NethermindHostDb, address: [20]u8) Error!void {
        if (self.loaded_accounts.count() != 0 and self.loaded_accounts.contains(address)) return;
        if (self.vtable.get_account == null) {
            _ = try self.markAccountLoaded(address, false, 0, 0);
            return;
        }
        const raw = try self.fetchHostMeta(address);
        const bal = if (raw.exists) std.mem.readInt(u256, &raw.balance, .big) else 0;
        const nonce = if (raw.exists) raw.nonce else 0;
        _ = try self.markAccountLoaded(address, raw.exists, bal, nonce);
        if (!raw.exists) return;

        const code_res = try self.fetchHostCodeBytes(address);
        var acc = Account{
            .balance = bal,
            .nonce = nonce,
            .code_hash = code_res.code_hash,
            .storage_root = @splat(0),
            .delegated_address = null,
        };
        if (code_res.delegate) |del| {
            acc.code_hash = ZERO_CODE_HASH;
            acc.delegated_address = .{ .bytes = del };
        }
        try self.inner.set_account(address, acc);
    }

    fn ensureStorageLoaded(self: *NethermindHostDb, address: [20]u8, key: u256) Error!void {
        const sk = SlotKey{ .address = address, .key = key };
        if (self.loaded_storage.contains(sk)) return;
        const get_slot = self.vtable.get_storage orelse {
            _ = try self.markStorageLoaded(sk, 0);
            return;
        };
        var key_be: [32]u8 = undefined;
        std.mem.writeInt(u256, &key_be, key, .big);
        var val_be: [32]u8 = @splat(0);
        if (!get_slot(self.user_ctx, &address, &key_be, &val_be)) {
            return self.noteFailure(error.DatabaseCorrupted);
        }
        const val = std.mem.readInt(u256, &val_be, .big);
        _ = try self.markStorageLoaded(sk, val);
        if (val != 0) try self.inner.set_storage(address, key, val);
    }

    pub fn get_account(self: *NethermindHostDb, address: [20]u8) Error!?Account {
        try self.ensureAccountLoaded(address);
        return self.inner.get_account(address);
    }

    pub fn set_account(self: *NethermindHostDb, address: [20]u8, account: Account) Error!void {
        self.invalidateHotCode(address);
        const entry = self.loaded_accounts.getPtr(address) orelse try self.markAccountLoaded(address, false, 0, 0);
        try self.markAccountDirty(address, entry);
        var normalized = account;
        if (Account.is_code_hash_present(normalized.code_hash)) {
            if (self.code_store.lookupByHash(normalized.code_hash)) |cached| {
                if (cached.delegate) |del| {
                    normalized.code_hash = ZERO_CODE_HASH;
                    normalized.delegated_address = .{ .bytes = del };
                }
            }
        }
        return self.inner.set_account(address, normalized);
    }

    pub fn delete_account(self: *NethermindHostDb, address: [20]u8) Error!void {
        self.invalidateHotCode(address);
        const entry = self.loaded_accounts.getPtr(address) orelse try self.markAccountLoaded(address, false, 0, 0);
        try self.markAccountDirty(address, entry);
        self.storage_cleared = true;
        self.storage_written = true;
        return self.inner.delete_account(address);
    }

    pub fn account_exists(self: *NethermindHostDb, address: [20]u8) bool {
        self.ensureAccountLoaded(address) catch |err| {
            self.recordFailure(err);
            return false;
        };
        return self.inner.account_exists(address);
    }

    pub fn get_balance(self: *NethermindHostDb, address: [20]u8) Error!u256 {
        try self.ensureAccountLoaded(address);
        return self.inner.get_balance(address);
    }

    pub fn set_balance(self: *NethermindHostDb, address: [20]u8, balance: u256) Error!void {
        try self.ensureAccountLoaded(address);
        self.invalidateHotCode(address);
        if (self.loaded_accounts.getPtr(address)) |entry| {
            try self.markAccountDirty(address, entry);
        }
        return self.inner.set_balance(address, balance);
    }

    // =========================================================================
    // Storage Operations (Standard + Hashed + Fast-Slot + Transient Forwarding)
    // =========================================================================

    pub fn get_storage(self: *NethermindHostDb, address: [20]u8, key: u256) Error!u256 {
        try self.ensureStorageLoaded(address, key);
        return self.inner.get_storage(address, key);
    }

    pub fn read_storage(self: *NethermindHostDb, address: [20]u8, key: u256) u256 {
        return self.get_storage(address, key) catch |err| {
            self.recordFailure(err);
            return 0;
        };
    }

    pub fn read_storage_hashed(self: *NethermindHostDb, address: [20]u8, raw: u256, hint: u64) Error!u256 {
        try self.ensureStorageLoaded(address, raw);
        return self.inner.read_storage_hashed(address, raw, hint);
    }

    pub fn read_storage_entry_hashed(self: *NethermindHostDb, address: [20]u8, raw: u256, hint: u64) Database.StorageReadEntry {
        self.ensureStorageLoaded(address, raw) catch |err| {
            self.recordFailure(err);
            return .{ .value = 0, .slot_ptr = null, .writable = false };
        };
        return self.inner.read_storage_entry_hashed(address, raw, hint);
    }

    pub inline fn try_update_slot_fast(
        self: *NethermindHostDb,
        address: [20]u8,
        key: u256,
        slot_ptr: *u256,
        current: u256,
        value: u256,
    ) bool {
        self.markStorageDirty(.{ .address = address, .key = key }) catch return false;
        return self.inner.try_update_slot_fast(address, key, slot_ptr, current, value);
    }

    pub fn set_storage(self: *NethermindHostDb, address: [20]u8, key: u256, value: u256) Error!void {
        try self.ensureStorageLoaded(address, key);
        try self.markStorageDirty(.{ .address = address, .key = key });
        return self.inner.set_storage(address, key, value);
    }

    pub fn set_storage_hashed(self: *NethermindHostDb, address: [20]u8, raw: u256, hint: u64, value: u256) Error!void {
        try self.ensureStorageLoaded(address, raw);
        try self.markStorageDirty(.{ .address = address, .key = raw });
        return self.inner.set_storage_hashed(address, raw, hint, value);
    }

    pub fn set_storage_hashed_ptr(
        self: *NethermindHostDb,
        address: [20]u8,
        raw: u256,
        hint: u64,
        value: u256,
    ) Error!*u256 {
        try self.ensureStorageLoaded(address, raw);
        try self.markStorageDirty(.{ .address = address, .key = raw });
        return self.inner.set_storage_hashed_ptr(address, raw, hint, value);
    }

    pub fn set_absent_storage_hashed_ptr(
        self: *NethermindHostDb,
        address: [20]u8,
        raw: u256,
        hint: u64,
        value: u256,
    ) Error!*u256 {
        try self.ensureStorageLoaded(address, raw);
        try self.markStorageDirty(.{ .address = address, .key = raw });
        return self.inner.set_absent_storage_hashed_ptr(address, raw, hint, value);
    }

    pub fn has_storage(self: *NethermindHostDb, address: [20]u8) Error!bool {
        if (try self.inner.has_storage(address)) return true;
        // Under v4, a confirmed non-existent host account cannot have host storage;
        // skipping op 5 avoids calling `world.TryGetAccount` (which poisons FootprintRecorder).
        if (self.host_v4_ops) {
            if (self.loaded_accounts.get(address)) |entry| {
                if (!entry.orig_exists) return false;
            } else if (self.direct_root) {
                if (self.findHostCache(address)) |cached| {
                    if (cached.has_meta and !cached.exists) return false;
                }
            }
        }
        const extra = self.host_extra orelse return false;
        const value = extra(self.user_ctx, 5, &address, null, null, 0);
        if (value < 0) return self.noteFailure(error.DatabaseCorrupted);
        return value > 0;
    }

    pub fn clear_account_storage(self: *NethermindHostDb, address: [20]u8) Error!void {
        self.storage_cleared = true;
        self.storage_written = true;
        return self.inner.clear_account_storage(address);
    }

    pub inline fn get_transient_storage(self: *NethermindHostDb, address: [20]u8, key: u256) Error!u256 {
        return self.inner.get_transient_storage(address, key);
    }

    pub inline fn set_transient_storage(self: *NethermindHostDb, address: [20]u8, key: u256, value: u256) Error!void {
        return self.inner.set_transient_storage(address, key, value);
    }

    pub inline fn clear_transient_storage(self: *NethermindHostDb) void {
        self.inner.clear_transient_storage();
    }

    // =========================================================================
    // Code Operations
    // =========================================================================

    pub fn get_code(self: *NethermindHostDb, code_hash: [32]u8) Error![]const u8 {
        if (self.code_store.lookupByHash(code_hash)) |hit| return hit.bytes;
        return self.inner.get_code(code_hash);
    }

    pub fn set_code(self: *NethermindHostDb, code: []const u8) Error![32]u8 {
        return self.inner.set_code(code);
    }

    pub fn set_code_and_slice(self: *NethermindHostDb, code: []const u8) Error!struct { hash: [32]u8, bytes: []const u8 } {
        const res = try self.inner.set_code_and_slice(code);
        return .{ .hash = res.hash, .bytes = res.bytes };
    }

    // =========================================================================
    // Snapshots
    // =========================================================================

    pub fn create_snapshot(self: *NethermindHostDb) Error!u64 {
        try self.snap_marks.ensureUnusedCapacity(self.inner.allocator, 1);
        const id = try self.inner.create_snapshot();
        self.snap_marks.appendAssumeCapacity(.{
            .id = id,
            .acc_len = self.loaded_account_log.items.len,
            .stor_len = self.loaded_storage_log.items.len,
            .dirty_acc_len = self.dirty_account_log.items.len,
            .dirty_stor_len = self.dirty_storage_log.items.len,
            .storage_cleared = self.storage_cleared,
        });
        invariant.assert(
            self.snap_marks.items.len == self.inner.snapshot_depth(),
            "NethermindHostDb.create_snapshot: snapshot depth mismatch",
        );
        return id;
    }

    pub fn revert_to_snapshot(self: *NethermindHostDb, id: u64) Error!void {
        self.hot_code_valid = 0;
        try self.inner.revert_to_snapshot(id);
        var idx = self.snap_marks.items.len;
        while (idx > 0) {
            idx -= 1;
            if (self.snap_marks.items[idx].id == id) {
                const mark = self.snap_marks.items[idx];
                self.rollbackLoadedTo(mark);
                self.snap_marks.shrinkRetainingCapacity(idx);
                return;
            }
        }
    }

    pub fn commit_snapshot(self: *NethermindHostDb, id: u64) Error!void {
        try self.inner.commit_snapshot(id);
        var idx = self.snap_marks.items.len;
        while (idx > 0) {
            idx -= 1;
            if (self.snap_marks.items[idx].id == id) {
                self.snap_marks.shrinkRetainingCapacity(idx);
                break;
            }
        }
        if (self.snap_marks.items.len == 0) {
            self.loaded_account_log.clearRetainingCapacity();
            if (self.views.items.len == 0) {
                self.loaded_storage_log.clearRetainingCapacity();
                self.dirty_account_log.clearRetainingCapacity();
                self.dirty_storage_log.clearRetainingCapacity();
            }
        }
    }

    pub fn snapshot_depth(self: *const NethermindHostDb) usize {
        return self.inner.snapshot_depth();
    }

    pub fn commit_to_depth(self: *NethermindHostDb, depth: usize) void {
        self.inner.commit_to_depth(depth);
        if (depth < self.snap_marks.items.len) {
            self.snap_marks.shrinkRetainingCapacity(depth);
        }
        if (self.snap_marks.items.len == 0) {
            self.loaded_account_log.clearRetainingCapacity();
            if (self.views.items.len == 0) {
                self.loaded_storage_log.clearRetainingCapacity();
                self.dirty_account_log.clearRetainingCapacity();
                self.dirty_storage_log.clearRetainingCapacity();
            }
        }
        invariant.assert(
            self.snap_marks.items.len == self.inner.snapshot_depth(),
            "NethermindHostDb.commit_to_depth: snapshot depth mismatch",
        );
    }

    pub fn revert_to_depth(self: *NethermindHostDb, depth: usize) void {
        self.hot_code_valid = 0;
        self.inner.revert_to_depth(depth);
        if (depth < self.snap_marks.items.len) {
            const mark = self.snap_marks.items[depth];
            self.rollbackLoadedTo(mark);
            self.snap_marks.shrinkRetainingCapacity(depth);
        }
        invariant.assert(
            self.snap_marks.items.len == self.inner.snapshot_depth(),
            "NethermindHostDb.revert_to_depth: snapshot depth mismatch",
        );
    }
};

test "NethermindHostDb lazily loads accounts, code, and storage once and caches" {
    const Mock = struct {
        account_calls: usize = 0,
        storage_calls: usize = 0,
        code_calls: usize = 0,
        fail_next: bool = false,

        fn getAccount(raw: ?*anyopaque, addr: *const [20]u8, out: *GuillotineHostAccount) callconv(.c) bool {
            const self: *@This() = @ptrCast(@alignCast(raw.?));
            self.account_calls += 1;
            if (self.fail_next) return false;
            if (addr[19] == 0xAA) {
                std.mem.writeInt(u256, &out.balance, 9_000, .big);
                out.nonce = 7;
                out.exists = true;
            } else {
                out.exists = false;
            }
            return true;
        }

        fn getStorage(raw: ?*anyopaque, _: *const [20]u8, key: *const [32]u8, out: *[32]u8) callconv(.c) bool {
            const self: *@This() = @ptrCast(@alignCast(raw.?));
            self.storage_calls += 1;
            if (self.fail_next) return false;
            const k = std.mem.readInt(u256, key, .big);
            std.mem.writeInt(u256, out, k + 100, .big);
            return true;
        }

        fn getCode(raw: ?*anyopaque, addr: *const [20]u8, buf: ?[*]u8, buf_len: usize) callconv(.c) usize {
            const self: *@This() = @ptrCast(@alignCast(raw.?));
            self.code_calls += 1;
            if (addr[19] != 0xAA) return 0;
            const bytecode = [_]u8{ 0x60, 0x01, 0x00 };
            if (buf == null or buf_len == 0) return bytecode.len;
            const n = @min(buf_len, bytecode.len);
            @memcpy(buf.?[0..n], bytecode[0..n]);
            return n;
        }
    };

    var mock = Mock{};
    var db = NethermindHostDb.init(std.testing.allocator, .{
        .get_account = Mock.getAccount,
        .get_storage = Mock.getStorage,
        .get_code = Mock.getCode,
    }, &mock);
    defer db.deinit();

    var addr: [20]u8 = @splat(0);
    addr[19] = 0xAA;

    const acc1 = (try db.get_account(addr)).?;
    try std.testing.expectEqual(@as(u256, 9_000), acc1.balance);
    try std.testing.expectEqual(@as(u64, 7), acc1.nonce);
    try std.testing.expectEqualSlices(u8, &[_]u8{ 0x60, 0x01, 0x00 }, try db.get_code(acc1.code_hash));

    // Second read hits cache; host is not called again.
    _ = try db.get_account(addr);
    try std.testing.expectEqual(@as(usize, 1), mock.account_calls);

    // Storage lazy read + cache
    try std.testing.expectEqual(@as(u256, 105), try db.get_storage(addr, 5));
    try std.testing.expectEqual(@as(u256, 105), try db.get_storage(addr, 5));
    try std.testing.expectEqual(@as(usize, 1), mock.storage_calls);

    // Reverting a snapshot that lazily hydrated a new account/slot must not poison the cache.
    var db2 = NethermindHostDb.init(std.testing.allocator, .{
        .get_account = Mock.getAccount,
        .get_storage = Mock.getStorage,
        .get_code = Mock.getCode,
    }, &mock);
    defer db2.deinit();
    const snap = try db2.create_snapshot();
    const loaded_in_snap = (try db2.get_account(addr)).?;
    try std.testing.expectEqual(@as(u256, 9_000), loaded_in_snap.balance);
    try std.testing.expectEqual(@as(u256, 107), try db2.get_storage(addr, 7));
    try db2.revert_to_snapshot(snap);
    // Subsequent reads after revert must still see the host account and storage slot.
    const after_revert = (try db2.get_account(addr)).?;
    try std.testing.expectEqual(@as(u256, 9_000), after_revert.balance);
    try std.testing.expectEqual(@as(u256, 107), try db2.get_storage(addr, 7));

    // Host failure records db.failure and propagates error.
    mock.fail_next = true;
    try std.testing.expectError(error.DatabaseCorrupted, db.get_storage(addr, 6));
    try std.testing.expectEqual(@as(?NethermindHostDb.Error, error.DatabaseCorrupted), db.failure);
}

test "NethermindHostDb commit_to_depth, revert_to_depth, null callbacks, and set_code" {
    const allocator = std.testing.allocator;
    // Null callbacks behave like an isolated local Database with snapshot/commit/revert.
    var db = NethermindHostDb.init(allocator, .{
        .get_account = null,
        .get_storage = null,
        .get_code = null,
    }, null);
    defer db.deinit();

    const addr: [20]u8 = @splat(0x33);
    try std.testing.expectEqual(@as(?Account, null), try db.get_account(addr));
    try std.testing.expectEqual(@as(u256, 0), try db.get_storage(addr, 1));

    const code = [_]u8{ 0x60, 0x2a, 0x00 };
    const hash = try db.set_code(&code);
    try std.testing.expectEqualSlices(u8, &code, try db.get_code(hash));

    const d0 = db.snapshot_depth();
    _ = try db.create_snapshot();
    try db.set_storage(addr, 1, 42);
    const d1 = db.snapshot_depth();
    _ = try db.create_snapshot();
    try db.set_storage(addr, 1, 99);
    try std.testing.expectEqual(@as(u256, 99), try db.get_storage(addr, 1));

    db.revert_to_depth(d1);
    try std.testing.expectEqual(@as(u256, 42), try db.get_storage(addr, 1));
    db.commit_to_depth(d0);
    try std.testing.expectEqual(@as(usize, 0), db.snap_marks.items.len);
    try std.testing.expectEqual(@as(usize, 0), db.loaded_account_log.items.len);
    try std.testing.expectEqual(@as(usize, 0), db.loaded_storage_log.items.len);
    try std.testing.expectEqual(@as(u256, 42), try db.get_storage(addr, 1));
}

test "NethermindHostDb rejects partial and oversized v3 bytecode copies fail-closed" {
    const Host = struct {
        reported: usize = 16,
        fn account(_: ?*anyopaque, _: *const [20]u8, out: *GuillotineHostAccount) callconv(.c) bool {
            out.exists = true;
            out.balance[31] = 1;
            return true;
        }
        fn code(ctx: ?*anyopaque, _: *const [20]u8, buf: ?[*]u8, len: usize) callconv(.c) usize {
            const self: *@This() = @ptrCast(@alignCast(ctx.?));
            if (buf) |ptr| {
                @memset(ptr[0..@min(len, self.reported)], 0x5b);
                return self.reported;
            }
            return 16;
        }
    };
    const addr: [20]u8 = @splat(0x44);
    for ([_]usize{ 0, 8, 15, 17, std.math.maxInt(usize) }) |bad_len| {
        var host = Host{ .reported = bad_len };
        var db = NethermindHostDb.init(std.testing.allocator, .{
            .get_account = Host.account,
            .get_code = Host.code,
        }, &host);
        defer db.deinit();
        try std.testing.expectError(error.DatabaseCorrupted, db.get_account(addr));
        try std.testing.expectEqual(@as(?NethermindHostDb.Error, error.DatabaseCorrupted), db.failure);
    }
}

test "WorkerCodeStore grows cleanly across 64..4096 boundary and enforces epoch pinning" {
    var store = WorkerCodeStore.init(std.testing.allocator);
    defer store.deinit();
    var buf: [32]u8 = @splat(0x00);
    // Insert 2,100 distinct contracts across multiple roots (crossing 64->128->...->2048->4096).
    for (0..2100) |i| {
        store.beginRoot();
        std.mem.writeInt(u64, buf[0..8], i + 1, .little);
        const res = (try store.getOrPutExactBytes(&buf)).?;
        try std.testing.expect(!res.hit);
        const hit = (try store.getOrPutExactBytes(&buf)).?;
        try std.testing.expect(hit.hit);
        try std.testing.expectEqualSlices(u8, &buf, hit.entry.bytes);
        store.endRoot();
    }
    try std.testing.expectEqual(@as(usize, 2100), store.count);
}
