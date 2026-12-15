use std::cell::RefCell as StateRefCell;
use std::ffi::c_void;
use std::sync::atomic::{AtomicI8, Ordering};

type P = *mut c_void;
const STATE_EVMC_OSAKA: i32 = 14;
const STATE_SMALL_ADDR_LIMIT: usize = 32;
const STATE_SMALL_SLOT_LIMIT: usize = 32;
const STATE_SMALL_ORIG_SCAN_LIMIT: usize = 64;
const STATE_SMALL_TRANSIENT_LIMIT: usize = 16;
const STATE_CODE_CACHE_SLOTS: usize = 32;

const DIRTY_ADDRS: u8 = 1 << 0;
const DIRTY_SLOTS: u8 = 1 << 1;
const DIRTY_WRITES: u8 = 1 << 2;
const DIRTY_RARE: u8 = 1 << 3;
const DIRTY_CODE_CACHE: u8 = 1 << 4;

#[derive(Clone, Copy)]
#[repr(C)]
struct StateMsg {
    kind: i32,
    flags: i32,
    depth: i32,
    gas: i64,
    recipient: [u8; 20],
    sender: [u8; 20],
    input: *const u8,
    len: usize,
    value: [u8; 32],
    salt: [u8; 32],
    target: [u8; 20],
    code: *const u8,
    size: usize,
}

#[derive(Default)]
#[repr(C)]
struct StateRet {
    status: i32,
    left: i64,
    refund: i64,
    data: *const u8,
    len: usize,
    release: P,
    created: [u8; 20],
    padding: [u8; 4],
}

#[repr(C)]
struct StateTx {
    price: [u8; 32],
    origin: [u8; 20],
    miner: [u8; 20],
    number: i64,
    timestamp: i64,
    limit: i64,
    randao: [u8; 32],
    chain: [u8; 32],
    base: [u8; 32],
    blob: [u8; 32],
    hashes: *const H256,
    count: usize,
    initcodes: P,
    initcount: usize,
}

#[repr(C)]
struct StateVtable {
    wb_load: unsafe extern "C" fn(
        P,
        *const [u8; 20],
        *const [u8; 32],
        *mut [u8; 32],
        *mut [u8; 32],
    ) -> i32,
    wb_apply: unsafe extern "C" fn(P, *const [u8; 20], *const u8, usize) -> i32,
    call: unsafe extern "C" fn(P, *const StateMsg, *mut StateRet),
    tx_context: unsafe extern "C" fn(P, *mut StateTx),
    access_account: unsafe extern "C" fn(P, *const [u8; 20]) -> i32,
    account_exists: unsafe extern "C" fn(P, *const [u8; 20]) -> i32,
    get_balance: unsafe extern "C" fn(P, *const [u8; 20], *mut [u8; 32]),
    get_code_size: unsafe extern "C" fn(P, *const [u8; 20]) -> usize,
    get_code_hash: unsafe extern "C" fn(P, *const [u8; 20], *mut [u8; 32]),
    copy_code: unsafe extern "C" fn(P, *const [u8; 20], usize, *mut u8, usize) -> usize,
    selfdestruct: unsafe extern "C" fn(P, *const [u8; 20], *const [u8; 20]) -> i32,
    get_block_hash: unsafe extern "C" fn(P, i64, *mut [u8; 32]),
    emit_log: unsafe extern "C" fn(P, *const [u8; 20], *const u8, usize, *const u8, usize),
    get_transient: unsafe extern "C" fn(P, *const [u8; 20], *const [u8; 32], *mut [u8; 32]),
    set_transient: unsafe extern "C" fn(P, *const [u8; 20], *const [u8; 32], *const [u8; 32]),
    get_storage: Option<unsafe extern "C" fn(P, *const [u8; 20], *const [u8; 32], *mut [u8; 32])>,
    set_storage:
        Option<unsafe extern "C" fn(P, *const [u8; 20], *const [u8; 32], *const [u8; 32]) -> i32>,
    access_storage: Option<unsafe extern "C" fn(P, *const [u8; 20], *const [u8; 32]) -> i32>,
}

const _: () = assert!(
    size_of::<StateMsg>() == 184
        && size_of::<StateRet>() == 72
        && size_of::<StateTx>() == 256
        && size_of::<StateVtable>() == 18 * size_of::<usize>()
);

#[expect(unsafe_code, reason = "C FFI declarations for c-stateful bridge")]
unsafe extern "C" {
    fn state_mode() -> i32;
    fn state_native(pre: i32);
    fn state_run_v2(user: P, vt: *const StateVtable, rev: i32, m: *mut StateMsg, r: *mut StateRet);
    fn state_free(r: *mut StateRet);
    fn state_output(r: *mut StateRet, data: *const u8, n: usize);
}

static STATE_MODE_CACHE: AtomicI8 = AtomicI8::new(-1);
static STATE_EMPTY_SEED: std::sync::OnceLock<ethrex_common::seeded_hash::SeededState> =
    std::sync::OnceLock::new();

#[inline(always)]
fn state_empty_seed() -> ethrex_common::seeded_hash::SeededState {
    STATE_EMPTY_SEED.get_or_init(Default::default).clone()
}

#[inline(always)]
fn state_mul_u256_u64(a: U256, b: u64) -> Option<U256> {
    if (a.0[2] | a.0[3]) == 0 {
        let a_lo = u128::from(a.0[0]) | (u128::from(a.0[1]) << 64);
        if let Some(prod) = a_lo.checked_mul(u128::from(b)) {
            #[expect(clippy::as_conversions, reason = "extract low 64 bits of u128 product")]
            let lo = prod as u64;
            #[expect(clippy::as_conversions, reason = "extract high 64 bits of u128 product")]
            let hi = (prod >> 64) as u64;
            return Some(U256([lo, hi, 0, 0]));
        }
    }
    a.checked_mul(U256::from(b))
}

#[inline(always)]
fn state_u256_add(a: U256, b: U256) -> Option<U256> {
    let (l0, c0) = a.0[0].overflowing_add(b.0[0]);
    let (l1a, c1a) = a.0[1].overflowing_add(b.0[1]);
    let (l1, c1b) = l1a.overflowing_add(u64::from(c0));
    let c1 = c1a | c1b;
    let (l2a, c2a) = a.0[2].overflowing_add(b.0[2]);
    let (l2, c2b) = l2a.overflowing_add(u64::from(c1));
    let c2 = c2a | c2b;
    let (l3a, c3a) = a.0[3].overflowing_add(b.0[3]);
    let (l3, c3b) = l3a.overflowing_add(u64::from(c2));
    if c3a | c3b {
        None
    } else {
        Some(U256([l0, l1, l2, l3]))
    }
}

#[inline(always)]
fn state_u256_sub(a: U256, b: U256) -> Option<U256> {
    let (l0, b0) = a.0[0].overflowing_sub(b.0[0]);
    let (l1a, b1a) = a.0[1].overflowing_sub(b.0[1]);
    let (l1, b1b) = l1a.overflowing_sub(u64::from(b0));
    let b1 = b1a | b1b;
    let (l2a, b2a) = a.0[2].overflowing_sub(b.0[2]);
    let (l2, b2b) = l2a.overflowing_sub(u64::from(b1));
    let b2 = b2a | b2b;
    let (l3a, b3a) = a.0[3].overflowing_sub(b.0[3]);
    let (l3, b3b) = l3a.overflowing_sub(u64::from(b2));
    if b3a | b3b {
        None
    } else {
        Some(U256([l0, l1, l2, l3]))
    }
}

#[inline(always)]
fn state_key_tail(k: &[u8; 32]) -> u64 {
    #[expect(unsafe_code, reason = "32-byte key always has 8 bytes at offset 24")]
    unsafe {
        std::ptr::read_unaligned(k.as_ptr().add(24).cast::<u64>())
    }
}

#[inline(always)]
fn state_slot_tag(fa: FastAddr, tail: u64) -> u64 {
    #[cfg(target_endian = "little")]
    let k_lo = tail >> 32;
    #[cfg(not(target_endian = "little"))]
    let k_lo = tail & 0xffff_ffff;
    (u64::from(fa.tail_ne) << 32) | k_lo
}

#[inline(always)]
fn state_mode_fast() -> bool {
    let cached = STATE_MODE_CACHE.load(Ordering::Acquire);
    if cached >= 0 {
        return cached != 0;
    }
    #[expect(unsafe_code, reason = "FFI call to cached mode query")]
    let m = unsafe { state_mode() };
    STATE_MODE_CACHE.store(if m != 0 { 1 } else { 0 }, Ordering::Release);
    m != 0
}

#[inline(always)]
#[expect(unsafe_code, reason = "FFI slice helper")]
unsafe fn state_bytes<'a>(p: *const u8, n: usize) -> &'a [u8] {
    if n == 0 {
        &[]
    } else {
        unsafe { std::slice::from_raw_parts(p, n) }
    }
}

/// 8-byte aligned representation of a 20-byte address.
/// Stores `tail_ne` in native endianness so comparisons and copies never byte-swap.
#[derive(Clone, Copy, Eq, Default)]
#[repr(C, align(8))]
struct FastAddr {
    lo: u64,
    hi: u64,
    tail_ne: u32,
}

impl PartialEq for FastAddr {
    #[inline(always)]
    fn eq(&self, other: &Self) -> bool {
        self.tail_ne == other.tail_ne && self.lo == other.lo && self.hi == other.hi
    }
}

impl FastAddr {
    #[inline(always)]
    fn from_bytes(b: &[u8; 20]) -> Self {
        #[expect(unsafe_code, reason = "20-byte address read as aligned-width unaligned loads")]
        unsafe {
            let p = b.as_ptr();
            Self {
                lo: std::ptr::read_unaligned(p.cast::<u64>()),
                hi: std::ptr::read_unaligned(p.add(8).cast::<u64>()),
                tail_ne: std::ptr::read_unaligned(p.add(16).cast::<u32>()),
            }
        }
    }

    #[inline(always)]
    fn to_address(self) -> Address {
        let mut out = [0u8; 20];
        let b0 = self.lo.to_ne_bytes();
        let b1 = self.hi.to_ne_bytes();
        let b2 = self.tail_ne.to_ne_bytes();
        out[0..8].copy_from_slice(&b0);
        out[8..16].copy_from_slice(&b1);
        out[16..20].copy_from_slice(&b2);
        Address::from(out)
    }

    #[inline(always)]
    fn is_bpo2_precompile(self) -> bool {
        if (self.lo | self.hi) != 0 {
            return false;
        }
        let tb = u32::from_be(self.tail_ne);
        tb.wrapping_sub(1) < 17 || tb == 0x0100
    }
}

#[inline(always)]
fn state_is_zero_32(w: &[u8; 32]) -> bool {
    let w0 = u64::from_ne_bytes([w[0], w[1], w[2], w[3], w[4], w[5], w[6], w[7]]);
    let w1 = u64::from_ne_bytes([w[8], w[9], w[10], w[11], w[12], w[13], w[14], w[15]]);
    let w2 = u64::from_ne_bytes([w[16], w[17], w[18], w[19], w[20], w[21], w[22], w[23]]);
    let w3 = u64::from_ne_bytes([w[24], w[25], w[26], w[27], w[28], w[29], w[30], w[31]]);
    (w0 | w1 | w2 | w3) == 0
}

#[inline(always)]
fn state_substate_has_slots(s: &Substate) -> bool {
    if !s.accessed_storage_slots.is_empty() {
        return true;
    }
    if let Some(p) = s.parent.as_deref() {
        if !p.accessed_storage_slots.is_empty() {
            return true;
        }
        if let Some(gp) = p.parent.as_deref() {
            return state_substate_has_slots_deep(gp);
        }
    }
    false
}

#[cold]
#[inline(never)]
fn state_substate_has_slots_deep(s: &Substate) -> bool {
    !s.accessed_storage_slots.is_empty()
        || s.parent.as_deref().is_some_and(state_substate_has_slots_deep)
}

struct StateAccountUndo {
    addr: Address,
    info: ethrex_common::types::AccountInfo,
    status: crate::account::AccountStatus,
    has_storage: bool,
    exists: bool,
}

#[derive(Clone, Copy)]
#[repr(C, align(64))]
struct StateCodeCacheEntry {
    lo: u64,
    hi: u64,
    tail_ne: u32,
    gen_id: u32,
    ptr: *const u8,
    len: usize,
    acc_ptr: *mut LevmAccount,
    accts_len: u32,
    _pad: u32,
}

const _: () = assert!(size_of::<StateCodeCacheEntry>() == 64);

impl StateCodeCacheEntry {
    const CONST_EMPTY: Self = Self {
        lo: 0,
        hi: 0,
        tail_ne: 0,
        gen_id: 0,
        ptr: std::ptr::null(),
        len: 0,
        acc_ptr: std::ptr::null_mut(),
        accts_len: 0,
        _pad: 0,
    };

    #[inline(always)]
    fn matches(&self, gen_id: u32, fa: FastAddr) -> bool {
        self.gen_id == gen_id
            && self.tail_ne == fa.tail_ne
            && self.lo == fa.lo
            && self.hi == fa.hi
    }
}

#[inline(always)]
#[expect(clippy::as_conversions, reason = "bit-masked cache index")]
fn state_code_cache_slot(fa: FastAddr) -> usize {
    #[cfg(target_endian = "little")]
    let h = (fa.tail_ne >> 24) ^ (fa.tail_ne >> 16);
    #[cfg(not(target_endian = "little"))]
    let h = fa.tail_ne ^ (fa.tail_ne >> 8);
    (h as usize) & (STATE_CODE_CACHE_SLOTS - 1)
}

#[derive(Clone, Copy)]
struct StateRareCheckpoint {
    code_undo_len: u32,
    created_len: u32,
    selfdestruct_len: u32,
    transient_undo_len: u32,
}

#[derive(Default)]
struct StateOverflow {
    orig_slots_map: SeededHashMap<(Address, H256), U256>,
    warm_addrs_set: SeededHashSet<Address>,
    warm_slots_set: SeededHashSet<(Address, H256)>,
    code_undo: Vec<H256>,
    created_addrs: Vec<Address>,
    selfdestruct_addrs: Vec<Address>,
    transient_vec: Vec<([u8; 20], [u8; 32], [u8; 32])>,
    transient_map: SeededHashMap<([u8; 20], [u8; 32]), [u8; 32]>,
    transient_undo: Vec<([u8; 20], [u8; 32], Option<[u8; 32]>)>,
    bal_cps: Vec<BlockAccessListCheckpoint>,
    rare_cps: Vec<StateRareCheckpoint>,
}

#[repr(C)]
struct StateScratch {
    // Hot flags packed in the very first cache line alongside hot Vec headers.
    dirty_bits: u8,
    // 0 = not inspected yet, 1 = initial addrs stored in warm_addrs[0..init_warm_len], 2 = check vm.substate.
    init_addrs_mode: u8,
    warm_addrs_using_set: bool,
    warm_slots_using_set: bool,
    transient_using_map: bool,
    slot_ptrs_len: u8,
    init_warm_len: u32,
    code_cache_gen: u32,
    slot_ptrs_storage_len: u32,
    // Non-zero only when a large tx (>64 writes) lazily synced `slot_undo[..orig_synced_len]`
    // into `overflow.orig_slots_map`.
    orig_synced_len: u32,
    warm_addr_tails: Vec<u32>,
    warm_addrs: Vec<FastAddr>,
    warm_slot_tags: Vec<u64>,
    slot_undo_tags: Vec<u64>,
    acct_undo: Vec<StateAccountUndo>,
    slot_undo: Vec<(Address, H256, U256)>,
    warm_slots: Vec<(FastAddr, H256)>,
    // Per-frame cached storage value pointers (zero stack-init cost per tx; invalidated via `slot_ptrs_len = 0`).
    slot_ptrs_tail: [u64; 4],
    slot_ptrs_val: [*mut U256; 4],
    slot_ptrs_key: [H256; 4],
    // Cold overflow sets & rare journals, lazily boxed on first use (const-initializable TLS!).
    overflow: Option<Box<StateOverflow>>,
    // Per-transaction direct-mapped 64B-aligned code + account-ptr cache.
    code_cache: [StateCodeCacheEntry; STATE_CODE_CACHE_SLOTS],
}

impl StateScratch {
    const fn const_new() -> Self {
        Self {
            dirty_bits: 0,
            init_addrs_mode: 0,
            warm_addrs_using_set: false,
            warm_slots_using_set: false,
            transient_using_map: false,
            slot_ptrs_len: 0,
            init_warm_len: 0,
            code_cache_gen: 1,
            slot_ptrs_storage_len: 0,
            orig_synced_len: 0,
            warm_addr_tails: Vec::new(),
            warm_addrs: Vec::new(),
            warm_slot_tags: Vec::new(),
            slot_undo_tags: Vec::new(),
            acct_undo: Vec::new(),
            slot_undo: Vec::new(),
            warm_slots: Vec::new(),
            slot_ptrs_tail: [0u64; 4],
            slot_ptrs_val: [std::ptr::null_mut(); 4],
            slot_ptrs_key: [H256::zero(); 4],
            overflow: None,
            code_cache: [StateCodeCacheEntry::CONST_EMPTY; STATE_CODE_CACHE_SLOTS],
        }
    }

    #[cold]
    #[inline(never)]
    fn alloc_overflow(&mut self) -> &mut StateOverflow {
        self.overflow
            .get_or_insert_with(|| Box::new(StateOverflow::default()))
    }

    #[inline(always)]
    fn overflow_mut(&mut self) -> &mut StateOverflow {
        if self.overflow.is_some() {
            #[expect(clippy::unwrap_used, reason = "checked is_some above")]
            self.overflow.as_deref_mut().unwrap()
        } else {
            self.alloc_overflow()
        }
    }

    #[inline(always)]
    fn invalidate_code_cache(&mut self) {
        let next = self.code_cache_gen.wrapping_add(1);
        if next == 0 {
            self.code_cache = [StateCodeCacheEntry::CONST_EMPTY; STATE_CODE_CACHE_SLOTS];
            self.code_cache_gen = 1;
        } else {
            self.code_cache_gen = next;
        }
    }

    #[inline(always)]
    fn reset(&mut self) {
        self.slot_ptrs_len = 0;
        let bits = self.dirty_bits;
        if bits == 0 {
            return;
        }
        self.reset_dirty(bits);
    }

    fn reset_dirty(&mut self, bits: u8) {
        self.dirty_bits = 0;
        if bits & DIRTY_ADDRS != 0 {
            self.warm_addr_tails.clear();
            self.warm_addrs.clear();
            self.init_addrs_mode = 0;
            self.init_warm_len = 0;
            if self.warm_addrs_using_set {
                if let Some(ov) = self.overflow.as_deref_mut() {
                    ov.warm_addrs_set.clear();
                }
                self.warm_addrs_using_set = false;
            }
        }
        if bits & DIRTY_SLOTS != 0 {
            self.warm_slots.clear();
            self.warm_slot_tags.clear();
            if self.warm_slots_using_set {
                if let Some(ov) = self.overflow.as_deref_mut() {
                    ov.warm_slots_set.clear();
                }
                self.warm_slots_using_set = false;
            }
        }
        if bits & DIRTY_WRITES != 0 {
            self.acct_undo.clear();
            self.slot_undo.clear();
            self.slot_undo_tags.clear();
            if self.orig_synced_len != 0 {
                if let Some(ov) = self.overflow.as_deref_mut() {
                    ov.orig_slots_map.clear();
                }
                self.orig_synced_len = 0;
            }
        }
        if bits & DIRTY_CODE_CACHE != 0 {
            self.invalidate_code_cache();
        }
        if bits & DIRTY_RARE != 0 {
            if let Some(ov) = self.overflow.as_deref_mut() {
                ov.code_undo.clear();
                ov.created_addrs.clear();
                ov.selfdestruct_addrs.clear();
                ov.transient_vec.clear();
                if self.transient_using_map {
                    ov.transient_map.clear();
                    self.transient_using_map = false;
                }
                ov.transient_undo.clear();
                ov.bal_cps.clear();
                ov.rare_cps.clear();
            } else {
                self.transient_using_map = false;
            }
        }
    }

    /// Returns the transaction-start original value of `(addr, key)` if modified by any
    /// unreverted write in this tx. Because reverted writes are popped from `slot_undo`
    /// (restoring `db` to the prior value), the FIRST entry in `slot_undo` for `(addr, key)`
    /// always holds the exact transaction-start original value.
    #[inline(always)]
    fn get_orig_slot(&mut self, addr: Address, key: H256, tag: u64) -> Option<U256> {
        if self.orig_synced_len != 0 || self.slot_undo_tags.len() > STATE_SMALL_ORIG_SCAN_LIMIT {
            return self.get_orig_slot_slow(addr, key);
        }
        for (i, &t) in self.slot_undo_tags.iter().enumerate() {
            if t == tag
                && let Some(&(a, k, prev)) = self.slot_undo.get(i)
                && a == addr
                && k == key
            {
                return Some(prev);
            }
        }
        None
    }

    #[cold]
    #[inline(never)]
    #[expect(clippy::as_conversions, reason = "undo journal length << u32::MAX")]
    fn get_orig_slot_slow(&mut self, addr: Address, key: H256) -> Option<U256> {
        let synced = self.orig_synced_len as usize;
        let len = self.slot_undo.len();
        let ov = self
            .overflow
            .get_or_insert_with(|| Box::new(StateOverflow::default()));
        if synced < len {
            ov.orig_slots_map.reserve(len.saturating_sub(synced));
            for &(a, k, prev) in self.slot_undo.get(synced..len).unwrap_or(&[]) {
                ov.orig_slots_map.entry((a, k)).or_insert(prev);
            }
            self.orig_synced_len = len as u32;
        }
        ov.orig_slots_map.get(&(addr, key)).copied()
    }
}

thread_local! {
    static STATE_SCRATCH: StateRefCell<StateScratch> =
        const { StateRefCell::new(StateScratch::const_new()) };
}

#[derive(Clone, Copy)]
struct StateCheckpoint {
    acct_undo_len: u32,
    slot_undo_len: u32,
    warm_addrs_len: u32,
    warm_slots_len: u32,
    logs_len: u32,
    // u32::MAX means DIRTY_RARE was unset at checkpoint time (all rare journals were 0).
    rare_idx: u32,
}

struct StateCtx<'vm, 'a> {
    vm: &'vm mut VM<'a>,
    scratch: &'vm mut StateScratch,
    cur_to_fa: FastAddr,
    cur_acc_ptr: *mut LevmAccount,
    cur_acc_map_len: u32,
    cur_is_static: bool,
    has_bal: bool,
    has_precompile_moves: bool,
    has_accessed_tracker: bool,
    has_initial_slots: bool,
    cur_depth: usize,
}

#[inline(always)]
#[expect(unsafe_code, reason = "FFI opaque user context pointer")]
unsafe fn ctx_mut<'a, 'b>(user: P) -> &'a mut StateCtx<'a, 'b> {
    unsafe { &mut *user.cast::<StateCtx<'a, 'b>>() }
}

impl<'vm, 'a> StateCtx<'vm, 'a> {
    #[inline(always)]
    #[expect(
        clippy::as_conversions,
        reason = "journal lengths are bounded by block gas limit (< 10^6 << u32::MAX)"
    )]
    fn checkpoint(&mut self) -> StateCheckpoint {
        let rare_idx = if (self.scratch.dirty_bits & DIRTY_RARE) != 0 || self.has_bal {
            self.push_rare_checkpoint()
        } else {
            u32::MAX
        };
        StateCheckpoint {
            acct_undo_len: self.scratch.acct_undo.len() as u32,
            slot_undo_len: self.scratch.slot_undo.len() as u32,
            warm_addrs_len: self.scratch.warm_addrs.len() as u32,
            warm_slots_len: self.scratch.warm_slots.len() as u32,
            logs_len: self.vm.substate.logs.len() as u32,
            rare_idx,
        }
    }

    #[cold]
    #[inline(never)]
    #[expect(clippy::as_conversions, reason = "journal lengths << u32::MAX")]
    fn push_rare_checkpoint(&mut self) -> u32 {
        self.scratch.dirty_bits |= DIRTY_RARE;
        let bal_cp = if self.has_bal {
            self.vm.db.bal_recorder.as_ref().map(|r| r.checkpoint())
        } else {
            None
        };
        let ov = self.scratch.overflow_mut();
        if let Some(cp) = bal_cp {
            ov.bal_cps.push(cp);
        }
        let idx = ov.rare_cps.len() as u32;
        ov.rare_cps.push(StateRareCheckpoint {
            code_undo_len: ov.code_undo.len() as u32,
            created_len: ov.created_addrs.len() as u32,
            selfdestruct_len: ov.selfdestruct_addrs.len() as u32,
            transient_undo_len: ov.transient_undo.len() as u32,
        });
        idx
    }

    #[cold]
    #[inline(never)]
    fn pop_rare_checkpoint_commit(&mut self) {
        if let Some(ov) = self.scratch.overflow.as_deref_mut() {
            ov.rare_cps.pop();
            if self.has_bal {
                ov.bal_cps.pop();
            }
        }
    }

    #[inline(never)]
    fn rollback(&mut self, cp: StateCheckpoint, pop_bal: bool) {
        self.scratch.slot_ptrs_len = 0;
        let acct_len = cp.acct_undo_len as usize;
        if self.scratch.acct_undo.len() > acct_len {
            self.scratch.invalidate_code_cache();
            while self.scratch.acct_undo.len() > acct_len {
                if let Some(u) = self.scratch.acct_undo.pop()
                    && let Some(cur) = self.vm.db.current_accounts_state.get_mut(&u.addr)
                {
                    cur.info = u.info;
                    cur.status = u.status;
                    cur.has_storage = u.has_storage;
                    cur.exists = u.exists;
                }
            }
        }
        let slot_len = cp.slot_undo_len as usize;
        if self.scratch.slot_undo.len() > slot_len {
            self.scratch.slot_undo_tags.truncate(slot_len);
            if (self.scratch.orig_synced_len as usize) > slot_len {
                if let Some(ov) = self.scratch.overflow.as_deref_mut() {
                    ov.orig_slots_map.clear();
                }
                self.scratch.orig_synced_len = 0;
            }
            while self.scratch.slot_undo.len() > slot_len {
                if let Some((addr, key, prev)) = self.scratch.slot_undo.pop()
                    && let Some(acc) = self.vm.db.current_accounts_state.get_mut(&addr)
                {
                    acc.storage.insert(key, prev);
                }
            }
        }
        let warm_addrs_len = (cp.warm_addrs_len as usize).max(self.scratch.init_warm_len as usize);
        if self.scratch.warm_addrs.len() > warm_addrs_len {
            self.scratch.warm_addr_tails.truncate(warm_addrs_len);
            if self.scratch.warm_addrs_using_set {
                let ov = self.scratch.overflow.as_deref_mut();
                if let Some(ov) = ov {
                    for a in self.scratch.warm_addrs.drain(warm_addrs_len..) {
                        ov.warm_addrs_set.remove(&a.to_address());
                    }
                } else {
                    self.scratch.warm_addrs.truncate(warm_addrs_len);
                }
            } else {
                self.scratch.warm_addrs.truncate(warm_addrs_len);
            }
        }
        let warm_slots_len = cp.warm_slots_len as usize;
        if self.scratch.warm_slots.len() > warm_slots_len {
            self.scratch.warm_slot_tags.truncate(warm_slots_len);
            if self.scratch.warm_slots_using_set {
                let ov = self.scratch.overflow.as_deref_mut();
                if let Some(ov) = ov {
                    for (a, k) in self.scratch.warm_slots.drain(warm_slots_len..) {
                        ov.warm_slots_set.remove(&(a.to_address(), k));
                    }
                } else {
                    self.scratch.warm_slots.truncate(warm_slots_len);
                }
            } else {
                self.scratch.warm_slots.truncate(warm_slots_len);
            }
        }
        let logs_len = cp.logs_len as usize;
        if self.vm.substate.logs.len() > logs_len {
            self.vm.substate.logs.truncate(logs_len);
        }
        if (self.scratch.dirty_bits & DIRTY_RARE) != 0 || cp.rare_idx != u32::MAX {
            self.rollback_rare(cp.rare_idx, pop_bal);
        }
    }

    #[cold]
    #[inline(never)]
    fn rollback_rare(&mut self, rare_idx: u32, pop_bal: bool) {
        let Some(ov) = self.scratch.overflow.as_deref_mut() else {
            return;
        };
        let rare = if rare_idx != u32::MAX {
            ov.rare_cps.pop().unwrap_or(StateRareCheckpoint {
                code_undo_len: 0,
                created_len: 0,
                selfdestruct_len: 0,
                transient_undo_len: 0,
            })
        } else {
            StateRareCheckpoint {
                code_undo_len: 0,
                created_len: 0,
                selfdestruct_len: 0,
                transient_undo_len: 0,
            }
        };
        let code_len = rare.code_undo_len as usize;
        let mut invalidated_code = false;
        if ov.code_undo.len() > code_len {
            invalidated_code = true;
            while ov.code_undo.len() > code_len {
                if let Some(hash) = ov.code_undo.pop() {
                    self.vm.db.evict_reverted_code(&hash);
                }
            }
        }
        ov.created_addrs.truncate(rare.created_len as usize);
        ov.selfdestruct_addrs
            .truncate(rare.selfdestruct_len as usize);
        let transient_len = rare.transient_undo_len as usize;
        let transient_using_map = self.scratch.transient_using_map;
        while ov.transient_undo.len() > transient_len {
            if let Some((a, k, prev)) = ov.transient_undo.pop() {
                if transient_using_map {
                    match prev {
                        Some(v) => {
                            ov.transient_map.insert((a, k), v);
                        }
                        None => {
                            ov.transient_map.remove(&(a, k));
                        }
                    }
                } else if let Some(pos) = ov
                    .transient_vec
                    .iter()
                    .position(|&(ea, ek, _)| ea == a && ek == k)
                {
                    match prev {
                        Some(v) => {
                            if let Some(slot) = ov.transient_vec.get_mut(pos) {
                                slot.2 = v;
                            }
                        }
                        None => {
                            ov.transient_vec.swap_remove(pos);
                        }
                    }
                }
            }
        }
        let bal_cp = if pop_bal && self.has_bal {
            ov.bal_cps.pop()
        } else {
            None
        };
        if invalidated_code {
            self.scratch.invalidate_code_cache();
        }
        if let Some(bal_cp) = bal_cp
            && let Some(recorder) = self.vm.db.bal_recorder.as_mut()
        {
            recorder.restore(bal_cp);
        }
    }

    #[inline(always)]
    fn is_precompile_fast(&self, fa: FastAddr, addr: &Address) -> bool {
        if self.has_precompile_moves {
            self.vm.address_is_precompile(addr)
        } else {
            fa.is_bpo2_precompile()
        }
    }

    #[inline(always)]
    fn load_account_ro(&mut self, addr: Address) -> Result<&LevmAccount, InternalError> {
        if !self.has_accessed_tracker
            && let Some(acc) = self.vm.db.current_accounts_state.get(&addr)
        {
            let ptr: *const LevmAccount = acc;
            #[expect(unsafe_code, reason = "conditional return of map borrow")]
            return Ok(unsafe { &*ptr });
        }
        self.vm.db.get_account(addr)
    }

    #[inline(always)]
    fn get_account_mut_journaled(
        &mut self,
        addr: Address,
    ) -> Result<&mut LevmAccount, InternalError> {
        self.scratch.dirty_bits |= DIRTY_WRITES;
        if !self.has_accessed_tracker
            && let Some(acc) = self.vm.db.current_accounts_state.get_mut(&addr)
        {
            self.scratch.acct_undo.push(StateAccountUndo {
                addr,
                info: acc.info.clone(),
                status: acc.status.clone(),
                has_storage: acc.has_storage,
                exists: acc.exists,
            });
            acc.mark_modified();
            let ptr: *mut LevmAccount = acc;
            #[expect(unsafe_code, reason = "conditional return of map borrow")]
            return Ok(unsafe { &mut *ptr });
        }
        let acc = self.vm.db.get_account(addr)?;
        self.scratch.acct_undo.push(StateAccountUndo {
            addr,
            info: acc.info.clone(),
            status: acc.status.clone(),
            has_storage: acc.has_storage,
            exists: acc.exists,
        });
        self.vm.db.get_account_mut(addr)
    }

    #[cold]
    #[inline(never)]
    #[expect(clippy::as_conversions, reason = "initial warm addresses <= 16")]
    fn init_warm_addrs_lazy(&mut self) {
        self.scratch.dirty_bits |= DIRTY_ADDRS;
        if self.vm.substate.accessed_addresses.is_empty() && self.vm.substate.parent.is_none() {
            let origin_fa = FastAddr::from_bytes(&self.vm.env.origin.0);
            let coinbase_fa = FastAddr::from_bytes(&self.vm.env.coinbase.0);
            let to_fa = FastAddr::from_bytes(&self.vm.current_call_frame.to.0);
            self.scratch.warm_addr_tails.push(origin_fa.tail_ne);
            self.scratch.warm_addrs.push(origin_fa);
            if coinbase_fa != origin_fa {
                self.scratch.warm_addr_tails.push(coinbase_fa.tail_ne);
                self.scratch.warm_addrs.push(coinbase_fa);
            }
            if to_fa != origin_fa && to_fa != coinbase_fa {
                self.scratch.warm_addr_tails.push(to_fa.tail_ne);
                self.scratch.warm_addrs.push(to_fa);
            }
            let code_addr = self.vm.current_call_frame.code_address;
            if code_addr != self.vm.current_call_frame.to {
                let code_fa = FastAddr::from_bytes(&code_addr.0);
                if code_fa != origin_fa && code_fa != coinbase_fa {
                    self.scratch.warm_addr_tails.push(code_fa.tail_ne);
                    self.scratch.warm_addrs.push(code_fa);
                }
            }
            self.scratch.init_warm_len = self.scratch.warm_addrs.len() as u32;
            self.scratch.init_addrs_mode = 1;
            return;
        }
        if self.cur_depth != 0 {
            self.scratch.init_addrs_mode = 2;
            return;
        }
        let start_len = self.scratch.warm_addrs.len();
        let mut cur = Some(&self.vm.substate);
        while let Some(s) = cur {
            if !s.accessed_addresses.is_empty() {
                if self
                    .scratch
                    .warm_addrs
                    .len()
                    .saturating_sub(start_len)
                    .saturating_add(s.accessed_addresses.len())
                    > 16
                {
                    self.scratch.warm_addr_tails.truncate(start_len);
                    self.scratch.warm_addrs.truncate(start_len);
                    self.scratch.init_addrs_mode = 2;
                    return;
                }
                for a in &s.accessed_addresses {
                    let fa = FastAddr::from_bytes(&a.0);
                    self.scratch.warm_addr_tails.push(fa.tail_ne);
                    self.scratch.warm_addrs.push(fa);
                }
            }
            cur = s.parent.as_deref();
        }
        self.scratch.init_warm_len = self.scratch.warm_addrs.len() as u32;
        self.scratch.init_addrs_mode = 1;
    }

    #[cold]
    #[inline(never)]
    fn access_account_set(&mut self, fa: FastAddr, addr: Address) -> bool {
        if !self.scratch.overflow_mut().warm_addrs_set.insert(addr) {
            return true;
        }
        self.scratch.warm_addr_tails.push(fa.tail_ne);
        self.scratch.warm_addrs.push(fa);
        false
    }

    #[cold]
    #[inline(never)]
    fn spill_warm_addrs(&mut self) {
        let ov = self
            .scratch
            .overflow
            .get_or_insert_with(|| Box::new(StateOverflow::default()));
        ov.warm_addrs_set
            .extend(self.scratch.warm_addrs.iter().map(|a| a.to_address()));
        self.scratch.warm_addrs_using_set = true;
    }

    /// Returns `true` if `addr` was ALREADY warm, `false` if cold (and marks it warm).
    #[inline(always)]
    fn access_account_fast(&mut self, fa: FastAddr, raw: &[u8; 20]) -> bool {
        if fa.is_bpo2_precompile() {
            return true;
        }
        if self.scratch.init_addrs_mode == 0 {
            self.init_warm_addrs_lazy();
        }
        if self.scratch.init_addrs_mode == 2
            && self.vm.substate.is_address_accessed(&Address::from(*raw))
        {
            return true;
        }
        if self.scratch.warm_addrs_using_set {
            return self.access_account_set(fa, Address::from(*raw));
        }
        let tail = fa.tail_ne;
        for (i, &t) in self.scratch.warm_addr_tails.iter().enumerate() {
            if t == tail
                && let Some(&a) = self.scratch.warm_addrs.get(i)
                && a.lo == fa.lo
                && a.hi == fa.hi
            {
                return true;
            }
        }
        self.scratch.warm_addr_tails.push(tail);
        self.scratch.warm_addrs.push(fa);
        if self.scratch.warm_addrs.len() > STATE_SMALL_ADDR_LIMIT {
            self.spill_warm_addrs();
        }
        false
    }

    #[cold]
    #[inline(never)]
    fn access_storage_slot_slow(
        &mut self,
        fa: FastAddr,
        addr: Address,
        key: H256,
        tag: u64,
    ) -> bool {
        if self
            .scratch
            .overflow
            .as_deref()
            .is_some_and(|ov| ov.warm_slots_set.contains(&(addr, key)))
        {
            return true;
        }
        if self.has_initial_slots && self.vm.substate.is_slot_accessed(&addr, &key) {
            return true;
        }
        self.scratch
            .overflow_mut()
            .warm_slots_set
            .insert((addr, key));
        self.scratch.warm_slot_tags.push(tag);
        self.scratch.warm_slots.push((fa, key));
        false
    }

    #[cold]
    #[inline(never)]
    fn spill_warm_slots(&mut self) {
        let ov = self
            .scratch
            .overflow
            .get_or_insert_with(|| Box::new(StateOverflow::default()));
        ov.warm_slots_set
            .extend(self.scratch.warm_slots.iter().map(|&(a, k)| (a.to_address(), k)));
        self.scratch.warm_slots_using_set = true;
    }

    /// Returns `true` if `(addr, key)` was ALREADY warm, `false` if cold (and marks it warm).
    #[inline(always)]
    fn access_storage_slot(&mut self, fa: FastAddr, raw: &[u8; 20], key: H256, tag: u64) -> bool {
        if self.scratch.warm_slots_using_set {
            return self.access_storage_slot_slow(fa, Address::from(*raw), key, tag);
        }
        for (i, &t) in self.scratch.warm_slot_tags.iter().enumerate() {
            if t == tag
                && let Some(&(a, k)) = self.scratch.warm_slots.get(i)
                && a == fa
                && k == key
            {
                return true;
            }
        }
        if self.has_initial_slots
            && self
                .vm
                .substate
                .is_slot_accessed(&Address::from(*raw), &key)
        {
            return true;
        }
        self.scratch.dirty_bits |= DIRTY_SLOTS;
        self.scratch.warm_slot_tags.push(tag);
        self.scratch.warm_slots.push((fa, key));
        if self.scratch.warm_slots.len() > STATE_SMALL_SLOT_LIMIT {
            self.spill_warm_slots();
        }
        false
    }

    #[inline(always)]
    fn is_account_created(&self, addr: &Address) -> bool {
        self.scratch
            .overflow
            .as_deref()
            .is_some_and(|ov| ov.created_addrs.contains(addr))
            || self.vm.substate.is_account_created(addr)
    }

    #[inline(always)]
    fn add_created_account(&mut self, addr: Address) {
        if !self.is_account_created(&addr) {
            self.scratch.dirty_bits |= DIRTY_RARE;
            self.scratch.overflow_mut().created_addrs.push(addr);
        }
    }

    #[inline(always)]
    fn add_selfdestruct(&mut self, addr: Address) -> bool {
        if self
            .scratch
            .overflow
            .as_deref()
            .is_some_and(|ov| ov.selfdestruct_addrs.contains(&addr))
            || self.vm.substate.is_selfdestruct(&addr)
        {
            return true;
        }
        self.scratch.dirty_bits |= DIRTY_RARE;
        self.scratch.overflow_mut().selfdestruct_addrs.push(addr);
        false
    }

    fn decrease_balance(&mut self, addr: Address, amount: U256) -> Result<(), InternalError> {
        let acc = self.get_account_mut_journaled(addr)?;
        let initial_balance = acc.info.balance;
        acc.info.balance = acc
            .info
            .balance
            .checked_sub(amount)
            .ok_or(InternalError::Underflow)?;
        let new_balance = acc.info.balance;
        if self.has_bal
            && let Some(recorder) = self.vm.db.bal_recorder.as_mut()
        {
            recorder.set_initial_balance(addr, initial_balance);
            recorder.record_balance_change(addr, new_balance);
        }
        Ok(())
    }

    fn increase_balance(&mut self, addr: Address, amount: U256) -> Result<(), InternalError> {
        let acc = self.get_account_mut_journaled(addr)?;
        let initial_balance = acc.info.balance;
        acc.info.balance = acc
            .info
            .balance
            .checked_add(amount)
            .ok_or(InternalError::Overflow)?;
        let new_balance = acc.info.balance;
        if self.has_bal
            && let Some(recorder) = self.vm.db.bal_recorder.as_mut()
        {
            recorder.set_initial_balance(addr, initial_balance);
            recorder.record_balance_change(addr, new_balance);
        }
        Ok(())
    }

    #[cold]
    #[inline(never)]
    fn transfer(&mut self, from: Address, to: Address, value: U256) -> Result<(), InternalError> {
        if !value.is_zero() {
            self.decrease_balance(from, value)?;
            self.increase_balance(to, value)?;
        }
        Ok(())
    }

    fn increment_nonce(&mut self, addr: Address) -> Result<u64, InternalError> {
        let acc = self.get_account_mut_journaled(addr)?;
        acc.info.nonce = acc
            .info
            .nonce
            .checked_add(1)
            .ok_or(InternalError::Overflow)?;
        let new_nonce = acc.info.nonce;
        if self.has_bal
            && let Some(recorder) = self.vm.db.bal_recorder.as_mut()
        {
            recorder.record_nonce_change(addr, new_nonce);
        }
        Ok(new_nonce)
    }

    fn update_bytecode(&mut self, addr: Address, new_bytecode: Code) -> Result<(), InternalError> {
        self.scratch.invalidate_code_cache();
        if self.has_bal
            && let Some(recorder) = self.vm.db.bal_recorder.as_mut()
        {
            let current_code_bytes = self
                .vm
                .db
                .current_accounts_state
                .get(&addr)
                .and_then(|account| self.vm.db.codes.get(&account.info.code_hash))
                .map(|c| c.code_bytes())
                .unwrap_or_default();
            let has_code = !current_code_bytes.is_empty();
            recorder.capture_initial_code_presence(addr, has_code);
            recorder.set_initial_code(addr, current_code_bytes);
            recorder.record_code_change(addr, new_bytecode.code_bytes());
        }
        let code_hash = new_bytecode.hash;
        let acc = self.get_account_mut_journaled(addr)?;
        acc.info.code_hash = code_hash;
        if let std::collections::hash_map::Entry::Vacant(entry) = self.vm.db.codes.entry(code_hash)
        {
            entry.insert(new_bytecode);
            self.scratch.dirty_bits |= DIRTY_RARE;
            self.scratch.overflow_mut().code_undo.push(code_hash);
        }
        Ok(())
    }

    #[cold]
    #[inline(never)]
    fn flush_backup_into_top_frame(&mut self) {
        let backup = &mut self.vm.current_call_frame.call_frame_backup;
        for u in &self.scratch.acct_undo {
            backup
                .original_accounts_info
                .entry(u.addr)
                .or_insert_with(|| LevmAccount {
                    info: u.info.clone(),
                    storage: Default::default(),
                    status: u.status.clone(),
                    has_storage: u.has_storage,
                    exists: u.exists,
                });
        }
        for &(addr, key, prev) in &self.scratch.slot_undo {
            backup
                .original_account_storage_slots
                .entry(addr)
                .or_default()
                .entry(key)
                .or_insert(prev);
        }
        if let Some(ov) = self.scratch.overflow.as_deref()
            && !ov.code_undo.is_empty()
        {
            backup
                .inserted_code_hashes
                .extend(ov.code_undo.iter().copied());
        }
    }

    #[cold]
    #[inline(never)]
    fn flush_substate_for_preserved_backup(&mut self) {
        let start = self.scratch.init_warm_len as usize;
        for a in self.scratch.warm_addrs.get(start..).unwrap_or(&[]) {
            self.vm.substate.accessed_addresses.insert(a.to_address());
        }
        for &(addr, key) in &self.scratch.warm_slots {
            self.vm
                .substate
                .accessed_storage_slots
                .entry(addr.to_address())
                .or_default()
                .insert(key);
        }
        if let Some(ov) = self.scratch.overflow.as_deref() {
            for &addr in &ov.created_addrs {
                self.vm.substate.created_accounts.insert(addr);
            }
        }
    }

    #[cold]
    #[inline(never)]
    fn state_child_create(
        &mut self,
        m: &StateMsg,
        r: &mut StateRet,
        depth: usize,
        child_depth: usize,
    ) -> Result<(), VMError> {
        let sender = Address::from(m.sender);
        let value_nonzero = !state_is_zero_32(&m.value);
        let value = if value_nonzero {
            U256::from_big_endian(&m.value)
        } else {
            U256::zero()
        };
        let (nonce, sender_balance) = {
            let acc = self.load_account_ro(sender)?;
            (acc.info.nonce, acc.info.balance)
        };
        if nonce == u64::MAX || (value_nonzero && sender_balance < value) {
            r.status = 1;
            r.left = m.gas;
            r.refund = 0;
            return Ok(());
        }
        #[expect(unsafe_code, reason = "FFI input slice")]
        let input = unsafe { state_bytes(m.input, m.len) };
        let target = if m.kind == 3 {
            ethrex_common::evm::calculate_create_address(sender, nonce)
        } else {
            crate::utils::calculate_create2_address(
                sender,
                input,
                U256::from_big_endian(&m.salt),
            )?
        };
        let target_fa = FastAddr::from_bytes(&target.0);
        self.access_account_fast(target_fa, &target.0);
        if self.has_bal
            && let Some(recorder) = self.vm.db.bal_recorder.as_mut()
        {
            recorder.record_touched_address(target);
        }
        self.increment_nonce(sender)?;
        if self.get_account_mut_journaled(target)?.create_would_collide() {
            r.status = 1;
            r.left = 0;
            r.refund = 0;
            return Ok(());
        }

        let cp = self.checkpoint();
        self.increment_nonce(target)?;
        if value_nonzero {
            self.transfer(sender, target, value)?;
            if self.vm.env.trace_eth_transfers {
                self.vm.add_eth_transfer_logs(sender, target, value);
            }
        }
        self.add_created_account(target);

        let prev_to_fa = self.cur_to_fa;
        let prev_acc_ptr = self.cur_acc_ptr;
        let prev_acc_map_len = self.cur_acc_map_len;
        let prev_static = self.cur_is_static;
        self.cur_to_fa = target_fa;
        self.cur_acc_ptr = std::ptr::null_mut();
        self.scratch.slot_ptrs_len = 0;
        self.cur_is_static = false;
        self.cur_depth = child_depth;

        let mut child_m = StateMsg {
            kind: 3,
            flags: 0,
            depth: m.depth,
            gas: m.gas,
            recipient: target.0,
            sender: m.sender,
            input: std::ptr::null(),
            len: 0,
            value: m.value,
            salt: [0; 32],
            target: target.0,
            code: if m.len == 0 {
                std::ptr::null()
            } else {
                m.input
            },
            size: m.len,
        };
        let mut child_r = StateRet::default();
        #[expect(unsafe_code, reason = "FFI call to c-stateful bridge")]
        unsafe {
            state_run_v2(
                std::ptr::from_mut(self).cast(),
                &STATE_VTABLE,
                STATE_EVMC_OSAKA,
                &mut child_m,
                &mut child_r,
            );
        }

        self.cur_to_fa = prev_to_fa;
        self.cur_acc_ptr = prev_acc_ptr;
        self.cur_acc_map_len = prev_acc_map_len;
        self.scratch.slot_ptrs_len = 0;
        self.cur_is_static = prev_static;
        self.cur_depth = depth;

        if child_r.status == 0 {
            #[expect(unsafe_code, reason = "FFI output slice")]
            let out_bytes = unsafe { state_bytes(child_r.data, child_r.len) };
            let out_len = out_bytes.len();
            let invalid_prefix = out_bytes
                .first()
                .is_some_and(|&b| b == crate::constants::EOF_PREFIX);
            let too_big = u64::try_from(out_len).unwrap_or(u64::MAX)
                > crate::constants::MAX_CODE_SIZE;
            let deposit_gas = u64::try_from(out_len)
                .ok()
                .and_then(|l| l.checked_mul(crate::gas_cost::CODE_DEPOSIT_COST));
            let left_after = deposit_gas.and_then(|dg| {
                i64::try_from(dg)
                    .ok()
                    .and_then(|dgi| child_r.left.checked_sub(dgi))
            });
            if invalid_prefix || too_big || left_after.is_none_or(|rem| rem < 0) {
                self.rollback(cp, true);
                r.status = 1;
                r.left = 0;
                r.refund = 0;
            } else {
                let deployed = if out_bytes.is_empty() {
                    Code::default()
                } else {
                    Code::from_bytecode(Bytes::copy_from_slice(out_bytes), self.vm.crypto)
                };
                self.update_bytecode(target, deployed)?;
                if cp.rare_idx != u32::MAX {
                    self.pop_rare_checkpoint_commit();
                }
                r.status = 0;
                r.left = left_after.unwrap_or(0);
                r.refund = child_r.refund;
                r.created = target.0;
            }
            if !child_r.release.is_null() {
                #[expect(unsafe_code, reason = "FFI release")]
                unsafe {
                    state_free(&mut child_r);
                }
            }
        } else {
            self.rollback(cp, true);
            if child_r.status == 2 {
                r.status = 2;
                r.left = child_r.left;
                r.refund = 0;
                if child_r.len != 0 {
                    if !child_r.release.is_null() {
                        r.data = child_r.data;
                        r.len = child_r.len;
                        r.release = child_r.release;
                        return Ok(());
                    }
                    #[expect(unsafe_code, reason = "FFI output copy")]
                    unsafe {
                        state_output(r, child_r.data, child_r.len);
                    }
                }
            } else {
                r.status = 1;
                r.left = 0;
                r.refund = 0;
            }
            if !child_r.release.is_null() {
                #[expect(unsafe_code, reason = "FFI release")]
                unsafe {
                    state_free(&mut child_r);
                }
            }
        }
        Ok(())
    }

    #[inline(never)]
    fn state_child_precompile(
        &mut self,
        m: &StateMsg,
        r: &mut StateRet,
        target: Address,
        should_transfer: bool,
        has_value: bool,
    ) -> Result<(), VMError> {
        let sender = Address::from(m.sender);
        let to = Address::from(m.recipient);
        let gas = u64::try_from(m.gas).map_err(|_| InternalError::Overflow)?;
        let value = if has_value {
            let v = U256::from_big_endian(&m.value);
            if self.load_account_ro(sender)?.info.balance < v {
                r.status = 1;
                r.left = m.gas;
                r.refund = 0;
                return Ok(());
            }
            v
        } else {
            U256::zero()
        };
        #[expect(unsafe_code, reason = "FFI precompile accounting")]
        unsafe {
            state_native(1);
        }
        if self.has_bal
            && let Some(recorder) = self.vm.db.bal_recorder.as_mut()
        {
            recorder.record_touched_address(target);
        }
        let precompile_address = if self.has_precompile_moves {
            self.vm.effective_precompile_address(target)
        } else {
            target
        };
        let mut gas_remaining = gas;
        #[expect(unsafe_code, reason = "FFI input slice")]
        let input = unsafe { state_bytes(m.input, m.len) };
        let res = precompiles::execute_precompile(
            precompile_address,
            input,
            &mut gas_remaining,
            Fork::BPO2,
            self.vm.db.store.precompile_cache(),
            self.vm.crypto,
            self.vm.stateless_validator,
        );
        match res {
            Ok(output) => {
                if should_transfer {
                    self.transfer(sender, to, value)?;
                    if self.vm.env.trace_eth_transfers {
                        self.vm
                            .add_call_eth_transfer_logs(sender, to, None, value);
                    }
                } else if has_value && self.vm.env.trace_eth_transfers {
                    self.vm
                        .add_call_eth_transfer_logs(sender, to, Some(target), value);
                }
                r.status = 0;
                r.left = i64::try_from(gas_remaining).map_err(|_| InternalError::Overflow)?;
                r.refund = 0;
                if !output.is_empty() {
                    #[expect(unsafe_code, reason = "FFI output copy")]
                    unsafe {
                        state_output(r, output.as_ptr(), output.len());
                    }
                }
            }
            Err(err) => {
                if err.should_propagate() {
                    return Err(err);
                }
                r.status = 1;
                r.left = 0;
                r.refund = 0;
            }
        }
        Ok(())
    }

    #[inline(always)]
    fn cache_slot_ptr(&mut self, tail: u64, key: H256, val_ptr: *mut U256, storage_len: u32) {
        let sc = &mut *self.scratch;
        if sc.slot_ptrs_len == 0 || sc.slot_ptrs_storage_len != storage_len {
            sc.slot_ptrs_storage_len = storage_len;
            sc.slot_ptrs_tail[0] = tail;
            sc.slot_ptrs_key[0] = key;
            sc.slot_ptrs_val[0] = val_ptr;
            sc.slot_ptrs_len = 1;
            return;
        }
        let n = usize::from(sc.slot_ptrs_len);
        if n < 4 {
            #[expect(clippy::indexing_slicing, reason = "n < 4")]
            {
                sc.slot_ptrs_tail[n] = tail;
                sc.slot_ptrs_key[n] = key;
                sc.slot_ptrs_val[n] = val_ptr;
            }
            sc.slot_ptrs_len = sc.slot_ptrs_len.wrapping_add(1);
        }
    }

    #[cold]
    #[inline(never)]
    #[expect(clippy::as_conversions, reason = "accounts len fits in u32")]
    #[expect(clippy::expect_used, reason = "Never unwind across C FFI")]
    fn resolve_code_slice_miss(
        &mut self,
        target_fa: FastAddr,
        target: Address,
        slot_idx: usize,
    ) -> (*const u8, usize, *mut LevmAccount, u32) {
        let (code_hash, acc_ptr, accts_len) = if !self.has_accessed_tracker {
            if let Some(acc) = self.vm.db.current_accounts_state.get_mut(&target) {
                let ch = acc.info.code_hash;
                let p: *mut LevmAccount = acc;
                let len = self.vm.db.current_accounts_state.len() as u32;
                (ch, p, len)
            } else {
                let ch = self
                    .vm
                    .db
                    .get_account(target)
                    .expect("EVMC client database error")
                    .info
                    .code_hash;
                let len = self.vm.db.current_accounts_state.len() as u32;
                let p = self
                    .vm
                    .db
                    .current_accounts_state
                    .get_mut(&target)
                    .map_or(std::ptr::null_mut(), |a| a as *mut LevmAccount);
                (ch, p, len)
            }
        } else {
            let ch = self
                .vm
                .db
                .get_account(target)
                .expect("EVMC client database error")
                .info
                .code_hash;
            (ch, std::ptr::null_mut(), 0)
        };
        // SAFETY: `db.codes` never evicts an entry that was already present prior to a child call
        // (`evict_reverted_code` only tracks entries inserted via `Entry::Vacant`), and `Code`'s
        // underlying `Bytes` buffer lives on the heap (or static memory) and never relocates on map
        // rehash. Therefore `(ptr, len)` stays valid for the full child call lifetime.
        let (ptr, len) = if code_hash != *ethrex_common::constants::EMPTY_KECCAK_HASH {
            let code = if let Some(c) = self.vm.db.codes.get(&code_hash) {
                c
            } else {
                self.vm
                    .db
                    .get_code(code_hash)
                    .expect("EVMC client database error")
            };
            let s = code.code();
            if s.is_empty() {
                (std::ptr::null(), 0)
            } else {
                (s.as_ptr(), s.len())
            }
        } else {
            (std::ptr::null(), 0)
        };
        if !self.has_accessed_tracker {
            self.scratch.dirty_bits |= DIRTY_CODE_CACHE;
            #[expect(clippy::indexing_slicing, reason = "masked to STATE_CODE_CACHE_SLOTS")]
            {
                self.scratch.code_cache[slot_idx] = StateCodeCacheEntry {
                    lo: target_fa.lo,
                    hi: target_fa.hi,
                    tail_ne: target_fa.tail_ne,
                    gen_id: self.scratch.code_cache_gen,
                    ptr,
                    len,
                    acc_ptr,
                    accts_len,
                    _pad: 0,
                };
            }
        }
        (ptr, len, acc_ptr, accts_len)
    }

    #[inline(always)]
    fn resolve_code_slice(
        &mut self,
        target_fa: FastAddr,
        target_raw: &[u8; 20],
    ) -> (*const u8, usize, *mut LevmAccount, u32) {
        let slot_idx = state_code_cache_slot(target_fa);
        if !self.has_accessed_tracker {
            #[expect(clippy::indexing_slicing, reason = "masked to STATE_CODE_CACHE_SLOTS")]
            let entry = self.scratch.code_cache[slot_idx];
            if entry.matches(self.scratch.code_cache_gen, target_fa) {
                return (entry.ptr, entry.len, entry.acc_ptr, entry.accts_len);
            }
        }
        self.resolve_code_slice_miss(target_fa, Address::from(*target_raw), slot_idx)
    }

    #[cold]
    #[inline(never)]
    #[expect(clippy::expect_used, reason = "Never unwind across C FFI")]
    fn state_child_has_sufficient_balance(&mut self, m: &StateMsg) -> bool {
        let sender = Address::from(m.sender);
        let v = U256::from_big_endian(&m.value);
        self.load_account_ro(sender)
            .expect("EVMC client database error")
            .info
            .balance
            >= v
    }

    #[cold]
    #[inline(never)]
    #[expect(clippy::expect_used, reason = "Never unwind across C FFI")]
    fn state_child_empty_code(
        &mut self,
        m: &StateMsg,
        r: &mut StateRet,
        should_transfer: bool,
        has_value: bool,
    ) {
        if has_value {
            let value = U256::from_big_endian(&m.value);
            let sender = Address::from(m.sender);
            let to = Address::from(m.recipient);
            if should_transfer {
                self.transfer(sender, to, value)
                    .expect("EVMC client database error");
                if self.vm.env.trace_eth_transfers {
                    self.vm.add_call_eth_transfer_logs(sender, to, None, value);
                }
            } else if self.vm.env.trace_eth_transfers {
                self.vm.add_call_eth_transfer_logs(
                    sender,
                    to,
                    Some(Address::from(m.target)),
                    value,
                );
            }
        }
        r.status = 0;
        r.left = m.gas;
        r.refund = 0;
        r.data = std::ptr::null();
        r.len = 0;
        r.release = std::ptr::null_mut();
    }

    #[cold]
    #[inline(never)]
    #[expect(clippy::expect_used, reason = "Never unwind across C FFI")]
    fn state_child_transfer(&mut self, m: &StateMsg, should_transfer: bool) {
        let value = U256::from_big_endian(&m.value);
        let sender = Address::from(m.sender);
        let to = Address::from(m.recipient);
        if should_transfer {
            self.transfer(sender, to, value)
                .expect("EVMC client database error");
            if self.vm.env.trace_eth_transfers {
                self.vm.add_call_eth_transfer_logs(sender, to, None, value);
            }
        } else if self.vm.env.trace_eth_transfers {
            self.vm.add_call_eth_transfer_logs(
                sender,
                to,
                Some(Address::from(m.target)),
                value,
            );
        }
    }

    #[inline(always)]
    #[expect(clippy::as_conversions, reason = "call depth is bounded by 1024")]
    #[expect(clippy::expect_used, reason = "Never unwind across C FFI")]
    fn state_child(&mut self, m: &StateMsg, r: &mut StateRet) {
        let depth = self.cur_depth;
        let child_depth = depth.wrapping_add(1);
        assert_eq!(child_depth as i32, m.depth);
        if m.kind >= 3 {
            self.state_child_create(m, r, depth, child_depth)
                .expect("EVMC client database error");
            return;
        }

        let target_fa = FastAddr::from_bytes(&m.target);
        let delegated = (m.flags & 2) != 0;
        let has_value = (m.kind == 0 || m.kind == 2) && !state_is_zero_32(&m.value);
        let should_transfer = m.kind == 0 && has_value;

        if !delegated && (self.has_precompile_moves || target_fa.is_bpo2_precompile()) {
            let target = Address::from(m.target);
            if self.is_precompile_fast(target_fa, &target) {
                self.scratch.slot_ptrs_len = 0;
                self.state_child_precompile(m, r, target, should_transfer, has_value)
                    .expect("EVMC client database error");
                return;
            }
        }

        if has_value && !self.state_child_has_sufficient_balance(m) {
            r.status = 1;
            r.left = m.gas;
            r.refund = 0;
            return;
        }

        let (code_ptr, code_len, child_acc_ptr, child_accts_len) =
            self.resolve_code_slice(target_fa, &m.target);
        if code_len == 0 {
            self.state_child_empty_code(m, r, should_transfer, has_value);
            return;
        }

        let cp = self.checkpoint();
        if has_value {
            self.state_child_transfer(m, should_transfer);
        }

        let prev_to_fa = self.cur_to_fa;
        let prev_acc_ptr = self.cur_acc_ptr;
        let prev_acc_map_len = self.cur_acc_map_len;
        let prev_static = self.cur_is_static;
        if m.kind == 0 && !delegated {
            self.cur_to_fa = target_fa;
            self.cur_acc_ptr = child_acc_ptr;
            self.cur_acc_map_len = child_accts_len;
        } else {
            let to_fa = FastAddr::from_bytes(&m.recipient);
            self.cur_to_fa = to_fa;
            if to_fa != prev_to_fa {
                self.cur_acc_ptr = std::ptr::null_mut();
            }
        }
        self.scratch.slot_ptrs_len = 0;
        self.cur_is_static = (m.flags & 1) != 0;
        self.cur_depth = child_depth;

        let mut child_m = *m;
        child_m.kind = 0;
        child_m.flags = m.flags & 1;
        if child_m.len == 0 {
            child_m.input = std::ptr::null();
        }
        child_m.code = code_ptr;
        child_m.size = code_len;

        // Write EVMC result directly into caller's `*r` to avoid a 72B stack temporary and copy.
        #[expect(unsafe_code, reason = "FFI call to c-stateful bridge")]
        unsafe {
            state_run_v2(
                std::ptr::from_mut(self).cast(),
                &STATE_VTABLE,
                STATE_EVMC_OSAKA,
                &mut child_m,
                r,
            );
        }

        self.cur_to_fa = prev_to_fa;
        self.cur_acc_ptr = prev_acc_ptr;
        self.cur_acc_map_len = prev_acc_map_len;
        self.scratch.slot_ptrs_len = 0;
        self.cur_is_static = prev_static;
        self.cur_depth = depth;

        if r.status == 0 {
            if cp.rare_idx != u32::MAX {
                self.pop_rare_checkpoint_commit();
            }
            if r.len != 0 && r.release.is_null() {
                #[expect(unsafe_code, reason = "FFI output copy for non-owned buffer")]
                unsafe {
                    state_output(r, r.data, r.len);
                }
            }
            return;
        }

        self.rollback(cp, true);
        if r.status == 2 {
            r.refund = 0;
            if r.len != 0 && r.release.is_null() {
                #[expect(unsafe_code, reason = "FFI output copy for non-owned buffer")]
                unsafe {
                    state_output(r, r.data, r.len);
                }
            }
        } else {
            if !r.release.is_null() {
                #[expect(unsafe_code, reason = "FFI release")]
                unsafe {
                    state_free(r);
                }
            }
            r.status = 1;
            r.left = 0;
            r.refund = 0;
            r.data = std::ptr::null();
            r.len = 0;
            r.release = std::ptr::null_mut();
        }
    }
}

#[cold]
#[inline(never)]
fn state_wb_load_slot_miss(ctx: &mut StateCtx<'_, '_>, address: Address, k: H256) -> U256 {
    ctx.scratch.slot_ptrs_len = 0;
    if let Some(acc) = ctx.vm.db.current_accounts_state.get(&address)
        && acc.status == crate::account::AccountStatus::DestroyedModified
    {
        return U256::zero();
    }
    #[expect(clippy::expect_used, reason = "Never unwind across C FFI")]
    ctx.vm
        .get_storage_value(address, k)
        .expect("EVMC client database error")
}

#[cold]
#[inline(never)]
#[expect(clippy::as_conversions, reason = "lengths fit in u32")]
fn state_wb_load_acct_miss(
    ctx: &mut StateCtx<'_, '_>,
    address: Address,
    tail: u64,
    k: H256,
) -> U256 {
    ctx.scratch.slot_ptrs_len = 0;
    if let Some(acc) = ctx.vm.db.current_accounts_state.get_mut(&address) {
        let acc_ptr: *mut LevmAccount = acc;
        let storage_len = acc.storage.len() as u32;
        if let Some(val_ref) = acc.storage.get_mut(&k) {
            let v = *val_ref;
            let val_ptr: *mut U256 = val_ref;
            if !ctx.has_accessed_tracker {
                ctx.cur_acc_ptr = acc_ptr;
                ctx.cur_acc_map_len = ctx.vm.db.current_accounts_state.len() as u32;
                ctx.cache_slot_ptr(tail, k, val_ptr, storage_len);
            }
            return v;
        }
        let is_destroyed_mod = acc.status == crate::account::AccountStatus::DestroyedModified;
        if !ctx.has_accessed_tracker {
            ctx.cur_acc_ptr = acc_ptr;
            ctx.cur_acc_map_len = ctx.vm.db.current_accounts_state.len() as u32;
        }
        if is_destroyed_mod {
            return U256::zero();
        }
    }
    #[expect(clippy::expect_used, reason = "Never unwind across C FFI")]
    ctx.vm
        .get_storage_value(address, k)
        .expect("EVMC client database error")
}

// Never unwind across the C boundary. A database error invalidates this process.
#[expect(unsafe_code, reason = "FFI callback")]
#[expect(clippy::as_conversions, reason = "lengths fit in u32")]
unsafe extern "C" fn state_wb_load(
    user: P,
    addr: *const [u8; 20],
    key: *const [u8; 32],
    original: *mut [u8; 32],
    current: *mut [u8; 32],
) -> i32 {
    let ctx = unsafe { ctx_mut(user) };
    let raw = unsafe { &*addr };
    let fa = FastAddr::from_bytes(raw);
    if fa != ctx.cur_to_fa {
        return -1;
    }
    let key_ref = unsafe { &*key };
    let tail = state_key_tail(key_ref);
    let tag = state_slot_tag(fa, tail);
    let k = H256(*key_ref);
    let warm = ctx.access_storage_slot(fa, raw, k, tag);
    let cur = if !ctx.cur_acc_ptr.is_null()
        && !ctx.has_accessed_tracker
        && ctx.vm.db.current_accounts_state.len() as u32 == ctx.cur_acc_map_len
    {
        let acc = unsafe { &mut *ctx.cur_acc_ptr };
        let storage_len = acc.storage.len() as u32;
        if let Some(val_ref) = acc.storage.get_mut(&k) {
            let v = *val_ref;
            let val_ptr: *mut U256 = val_ref;
            ctx.cache_slot_ptr(tail, k, val_ptr, storage_len);
            v
        } else {
            state_wb_load_slot_miss(ctx, Address::from(*raw), k)
        }
    } else {
        state_wb_load_acct_miss(ctx, Address::from(*raw), tail, k)
    };
    let cur_be = cur.to_big_endian();
    // A cold slot cannot have an unreverted write in this transaction (any write first warmed
    // the slot, and rollback of warmth also rolled back the write), so `orig == cur` when `!warm`.
    let orig_be = if !warm || ctx.scratch.slot_undo_tags.is_empty() {
        cur_be
    } else {
        match ctx.scratch.get_orig_slot(Address::from(*raw), k, tag) {
            Some(o) if o != cur => o.to_big_endian(),
            _ => cur_be,
        }
    };
    unsafe {
        *original = orig_be;
        *current = cur_be;
    }
    i32::from(warm)
}

#[cold]
#[inline(never)]
fn state_wb_apply_abort(ctx: &mut StateCtx<'_, '_>, acct_undo_mark: usize, slot_undo_mark: usize) {
    ctx.scratch.slot_ptrs_len = 0;
    if ctx.scratch.slot_undo.len() > slot_undo_mark {
        ctx.scratch.slot_undo_tags.truncate(slot_undo_mark);
        if (ctx.scratch.orig_synced_len as usize) > slot_undo_mark {
            if let Some(ov) = ctx.scratch.overflow.as_deref_mut() {
                ov.orig_slots_map.clear();
            }
            ctx.scratch.orig_synced_len = 0;
        }
        while ctx.scratch.slot_undo.len() > slot_undo_mark {
            if let Some((a, k, prev)) = ctx.scratch.slot_undo.pop()
                && let Some(a_mut) = ctx.vm.db.current_accounts_state.get_mut(&a)
            {
                a_mut.storage.insert(k, prev);
            }
        }
    }
    while ctx.scratch.acct_undo.len() > acct_undo_mark {
        if let Some(u) = ctx.scratch.acct_undo.pop()
            && let Some(a_mut) = ctx.vm.db.current_accounts_state.get_mut(&u.addr)
        {
            a_mut.info = u.info;
            a_mut.status = u.status;
            a_mut.has_storage = u.has_storage;
            a_mut.exists = u.exists;
        }
    }
}

#[cold]
#[inline(never)]
#[expect(clippy::as_conversions, reason = "accounts len fits in u32")]
fn state_wb_apply_resolve_acc(ctx: &mut StateCtx<'_, '_>, address: Address) -> *mut LevmAccount {
    ctx.scratch.slot_ptrs_len = 0;
    if ctx.has_accessed_tracker {
        #[expect(clippy::expect_used, reason = "Never unwind across C FFI")]
        let _ = ctx
            .vm
            .db
            .get_account(address)
            .expect("EVMC client database error");
    }
    if let Some(a) = ctx.vm.db.current_accounts_state.get_mut(&address) {
        let p: *mut LevmAccount = a;
        if !ctx.has_accessed_tracker {
            ctx.cur_acc_ptr = p;
            ctx.cur_acc_map_len = ctx.vm.db.current_accounts_state.len() as u32;
        }
        return p;
    }
    #[expect(clippy::expect_used, reason = "Never unwind across C FFI")]
    let _ = ctx
        .vm
        .db
        .get_account(address)
        .expect("EVMC client database error");
    if let Some(a) = ctx.vm.db.current_accounts_state.get_mut(&address) {
        let p: *mut LevmAccount = a;
        if !ctx.has_accessed_tracker {
            ctx.cur_acc_ptr = p;
            ctx.cur_acc_map_len = ctx.vm.db.current_accounts_state.len() as u32;
        }
        p
    } else {
        std::ptr::null_mut()
    }
}

#[cold]
#[inline(never)]
#[expect(unsafe_code, reason = "raw pointer field update")]
fn state_wb_apply_mark_acct_modified(
    ctx: &mut StateCtx<'_, '_>,
    address: Address,
    acc_ptr: *mut LevmAccount,
) {
    let acc = unsafe { &mut *acc_ptr };
    ctx.scratch.acct_undo.push(StateAccountUndo {
        addr: address,
        info: acc.info.clone(),
        status: acc.status.clone(),
        has_storage: acc.has_storage,
        exists: acc.exists,
    });
    acc.mark_modified();
}

enum StateSlotApply {
    Done(U256),
    TailFinished(i32),
}

#[cold]
#[inline(never)]
#[allow(clippy::too_many_arguments)]
#[expect(unsafe_code, reason = "validated acc_ptr deref")]
fn state_wb_apply_slot_miss(
    ctx: &mut StateCtx<'_, '_>,
    fa: FastAddr,
    address: Address,
    acc_ptr: *mut LevmAccount,
    recs: &[[[u8; 32]; 3]],
    idx: usize,
    key: H256,
    expected_u256: U256,
    next_u256: U256,
    acct_undo_mark: usize,
    slot_undo_mark: usize,
) -> StateSlotApply {
    let acc = unsafe { &mut *acc_ptr };
    if let Some(val_ref) = acc.storage.get_mut(&key) {
        let c = *val_ref;
        if c != expected_u256 {
            state_wb_apply_abort(ctx, acct_undo_mark, slot_undo_mark);
            return StateSlotApply::TailFinished(0);
        }
        if c != next_u256 {
            *val_ref = next_u256;
        }
        return StateSlotApply::Done(c);
    }
    if acc.status == crate::account::AccountStatus::DestroyedModified {
        let c = U256::zero();
        if c != expected_u256 {
            state_wb_apply_abort(ctx, acct_undo_mark, slot_undo_mark);
            return StateSlotApply::TailFinished(0);
        }
        acc.storage.insert(key, next_u256);
        ctx.scratch.slot_ptrs_len = 0;
        return StateSlotApply::Done(c);
    }
    ctx.scratch.slot_ptrs_len = 0;
    StateSlotApply::TailFinished(state_wb_apply_cold_tail(
        ctx,
        fa,
        address,
        recs.get(idx..).unwrap_or(&[]),
        acct_undo_mark,
        slot_undo_mark,
    ))
}

#[cold]
#[inline(never)]
fn state_wb_apply_record_bal(
    ctx: &mut StateCtx<'_, '_>,
    address: Address,
    slot: &[u8; 32],
    cur: U256,
    next_u256: U256,
) {
    if let Some(recorder) = ctx.vm.db.bal_recorder.as_mut() {
        let slot_key = U256::from_big_endian(slot);
        if next_u256 != cur {
            recorder.capture_pre_storage(address, slot_key, cur);
            recorder.record_storage_write(address, slot_key, next_u256);
        } else {
            recorder.record_storage_read(address, slot_key);
        }
    }
}

#[expect(unsafe_code, reason = "FFI callback")]
#[expect(clippy::as_conversions, reason = "lengths fit in u32")]
unsafe extern "C" fn state_wb_apply(
    user: P,
    addr: *const [u8; 20],
    records: *const u8,
    count: usize,
) -> i32 {
    let ctx = unsafe { ctx_mut(user) };
    let raw = unsafe { &*addr };
    let fa = FastAddr::from_bytes(raw);
    if fa != ctx.cur_to_fa || ctx.cur_is_static || !(1..=64).contains(&count) {
        return 0;
    }
    let address = Address::from(*raw);
    let recs = unsafe { std::slice::from_raw_parts(records.cast::<[[u8; 32]; 3]>(), count) };
    let acct_undo_mark = ctx.scratch.acct_undo.len();
    let slot_undo_mark = ctx.scratch.slot_undo.len();
    ctx.scratch.dirty_bits |= DIRTY_WRITES;

    let acc_ptr = if !ctx.cur_acc_ptr.is_null()
        && !ctx.has_accessed_tracker
        && ctx.vm.db.current_accounts_state.len() as u32 == ctx.cur_acc_map_len
    {
        ctx.cur_acc_ptr
    } else {
        let p = state_wb_apply_resolve_acc(ctx, address);
        if p.is_null() {
            return 0;
        }
        p
    };

    unsafe {
        if (*acc_ptr).status == crate::account::AccountStatus::Unmodified
            || (*acc_ptr).status == crate::account::AccountStatus::Destroyed
            || !(*acc_ptr).exists
        {
            state_wb_apply_mark_acct_modified(ctx, address, acc_ptr);
        }
        if ctx.scratch.slot_ptrs_len != 0
            && (*acc_ptr).storage.len() as u32 != ctx.scratch.slot_ptrs_storage_len
        {
            ctx.scratch.slot_ptrs_len = 0;
        }
    }

    for (idx, [slot, expected, next]) in recs.iter().enumerate() {
        let key = H256(*slot);
        let tail = state_key_tail(slot);
        let expected_u256 = U256::from_big_endian(expected);
        let next_u256 = U256::from_big_endian(next);

        let mut hit_ptr: *mut U256 = std::ptr::null_mut();
        let n = usize::from(ctx.scratch.slot_ptrs_len).min(4);
        for i in 0..n {
            #[expect(clippy::indexing_slicing, reason = "i < n <= 4")]
            if ctx.scratch.slot_ptrs_tail[i] == tail && ctx.scratch.slot_ptrs_key[i] == key {
                hit_ptr = ctx.scratch.slot_ptrs_val[i];
                break;
            }
        }

        let cur = if !hit_ptr.is_null() {
            let c = unsafe { *hit_ptr };
            if c != expected_u256 {
                state_wb_apply_abort(ctx, acct_undo_mark, slot_undo_mark);
                return 0;
            }
            if c != next_u256 {
                unsafe { *hit_ptr = next_u256 };
                let tag = state_slot_tag(fa, tail);
                ctx.scratch.slot_undo_tags.push(tag);
                ctx.scratch.slot_undo.push((address, key, c));
            }
            c
        } else {
            let c = match state_wb_apply_slot_miss(
                ctx,
                fa,
                address,
                acc_ptr,
                recs,
                idx,
                key,
                expected_u256,
                next_u256,
                acct_undo_mark,
                slot_undo_mark,
            ) {
                StateSlotApply::Done(c) => c,
                StateSlotApply::TailFinished(rc) => return rc,
            };
            if c != next_u256 {
                let tag = state_slot_tag(fa, tail);
                ctx.scratch.slot_undo_tags.push(tag);
                ctx.scratch.slot_undo.push((address, key, c));
            }
            c
        };

        if ctx.has_bal {
            state_wb_apply_record_bal(ctx, address, slot, cur, next_u256);
        }
    }
    1
}

#[cold]
#[inline(never)]
fn state_wb_apply_cold_tail(
    ctx: &mut StateCtx<'_, '_>,
    fa: FastAddr,
    address: Address,
    recs: &[[[u8; 32]; 3]],
    acct_undo_mark: usize,
    slot_undo_mark: usize,
) -> i32 {
    ctx.scratch.slot_ptrs_len = 0;
    for [slot, expected, next] in recs {
        let key = H256(*slot);
        let expected_u256 = U256::from_big_endian(expected);
        let next_u256 = U256::from_big_endian(next);
        #[expect(clippy::expect_used, reason = "Never unwind across C FFI")]
        let cur = ctx
            .vm
            .get_storage_value(address, key)
            .expect("EVMC client database error");
        if cur != expected_u256 {
            state_wb_apply_abort(ctx, acct_undo_mark, slot_undo_mark);
            return 0;
        }
        if let Some(a_mut) = ctx.vm.db.current_accounts_state.get_mut(&address) {
            a_mut.storage.insert(key, next_u256);
        }
        if cur != next_u256 {
            let tag = state_slot_tag(fa, state_key_tail(slot));
            ctx.scratch.slot_undo_tags.push(tag);
            ctx.scratch.slot_undo.push((address, key, cur));
        }
        if ctx.has_bal {
            state_wb_apply_record_bal(ctx, address, slot, cur, next_u256);
        }
    }
    1
}

#[expect(unsafe_code, reason = "FFI callback")]
unsafe extern "C" fn state_call_cb(user: P, m: *const StateMsg, r: *mut StateRet) {
    let ctx = unsafe { ctx_mut(user) };
    ctx.state_child(unsafe { &*m }, unsafe { &mut *r });
}

#[expect(unsafe_code, reason = "FFI callback")]
#[expect(clippy::as_conversions, reason = "EVMC ABI uses signed 64-bit block fields")]
unsafe extern "C" fn state_tx_cb(user: P, out: *mut StateTx) {
    let ctx = unsafe { ctx_mut(user) };
    let t = unsafe { &mut *out };
    let e = &ctx.vm.env;
    t.price = e.gas_price.to_big_endian();
    t.origin = e.origin.0;
    t.miner = e.coinbase.0;
    t.number = e.block_number as i64;
    t.timestamp = e.timestamp as i64;
    t.limit = e.block_gas_limit as i64;
    t.randao = e.prev_randao.unwrap_or_default().0;
    t.chain = e.chain_id.to_big_endian();
    t.base = e.base_fee_per_gas.to_big_endian();
    t.blob = e.base_blob_fee_per_gas.to_big_endian();
    t.hashes = e.tx_blob_hashes.as_ptr();
    t.count = e.tx_blob_hashes.len();
}

#[expect(unsafe_code, reason = "FFI callback")]
unsafe extern "C" fn state_access_account_cb(user: P, addr: *const [u8; 20]) -> i32 {
    let ctx = unsafe { ctx_mut(user) };
    let raw = unsafe { &*addr };
    let fa = FastAddr::from_bytes(raw);
    i32::from(ctx.access_account_fast(fa, raw))
}

#[expect(unsafe_code, reason = "FFI callback")]
unsafe extern "C" fn state_account_exists_cb(user: P, addr: *const [u8; 20]) -> i32 {
    let ctx = unsafe { ctx_mut(user) };
    #[expect(clippy::expect_used, reason = "Never unwind across C FFI")]
    let empty = ctx
        .load_account_ro(Address::from(unsafe { *addr }))
        .expect("EVMC client database error")
        .is_empty();
    i32::from(!empty)
}

#[expect(unsafe_code, reason = "FFI callback")]
unsafe extern "C" fn state_get_balance_cb(user: P, addr: *const [u8; 20], out: *mut [u8; 32]) {
    let ctx = unsafe { ctx_mut(user) };
    #[expect(clippy::expect_used, reason = "Never unwind across C FFI")]
    let bal = ctx
        .load_account_ro(Address::from(unsafe { *addr }))
        .expect("EVMC client database error")
        .info
        .balance
        .to_big_endian();
    unsafe { *out = bal };
}

#[cold]
#[inline(never)]
#[expect(clippy::as_conversions, reason = "accounts len fits in u32")]
fn state_get_code_size_miss(
    ctx: &mut StateCtx<'_, '_>,
    fa: FastAddr,
    raw: &[u8; 20],
    slot_idx: usize,
) -> usize {
    let address = Address::from(*raw);
    let (code_hash, acc_ptr, accts_len) = if !ctx.has_accessed_tracker {
        if let Some(acc) = ctx.vm.db.current_accounts_state.get_mut(&address) {
            let ch = acc.info.code_hash;
            let p: *mut LevmAccount = acc;
            let len = ctx.vm.db.current_accounts_state.len() as u32;
            (ch, p, len)
        } else {
            #[expect(clippy::expect_used, reason = "Never unwind across C FFI")]
            let ch = ctx
                .vm
                .db
                .get_account(address)
                .expect("EVMC client database error")
                .info
                .code_hash;
            let len = ctx.vm.db.current_accounts_state.len() as u32;
            let p = ctx
                .vm
                .db
                .current_accounts_state
                .get_mut(&address)
                .map_or(std::ptr::null_mut(), |a| a as *mut LevmAccount);
            (ch, p, len)
        }
    } else {
        #[expect(clippy::expect_used, reason = "Never unwind across C FFI")]
        let ch = ctx
            .load_account_ro(address)
            .expect("EVMC client database error")
            .info
            .code_hash;
        (ch, std::ptr::null_mut(), 0)
    };
    if code_hash == *ethrex_common::constants::EMPTY_KECCAK_HASH {
        if !ctx.has_accessed_tracker {
            ctx.scratch.dirty_bits |= DIRTY_CODE_CACHE;
            #[expect(clippy::indexing_slicing, reason = "masked to STATE_CODE_CACHE_SLOTS")]
            {
                ctx.scratch.code_cache[slot_idx] = StateCodeCacheEntry {
                    lo: fa.lo,
                    hi: fa.hi,
                    tail_ne: fa.tail_ne,
                    gen_id: ctx.scratch.code_cache_gen,
                    ptr: std::ptr::null(),
                    len: 0,
                    acc_ptr,
                    accts_len,
                    _pad: 0,
                };
            }
        }
        return 0;
    }
    if let Some(code) = ctx.vm.db.codes.get(&code_hash) {
        let s = code.code();
        let len = s.len();
        if !ctx.has_accessed_tracker {
            ctx.scratch.dirty_bits |= DIRTY_CODE_CACHE;
            #[expect(clippy::indexing_slicing, reason = "masked to STATE_CODE_CACHE_SLOTS")]
            {
                ctx.scratch.code_cache[slot_idx] = StateCodeCacheEntry {
                    lo: fa.lo,
                    hi: fa.hi,
                    tail_ne: fa.tail_ne,
                    gen_id: ctx.scratch.code_cache_gen,
                    ptr: if len == 0 {
                        std::ptr::null()
                    } else {
                        s.as_ptr()
                    },
                    len,
                    acc_ptr,
                    accts_len,
                    _pad: 0,
                };
            }
        }
        return len;
    }
    #[expect(clippy::expect_used, reason = "Never unwind across C FFI")]
    let meta = ctx
        .vm
        .db
        .get_code_metadata(code_hash)
        .expect("EVMC client database error");
    usize::try_from(meta.length).unwrap_or(usize::MAX)
}

#[expect(unsafe_code, reason = "FFI callback")]
unsafe extern "C" fn state_get_code_size_cb(user: P, addr: *const [u8; 20]) -> usize {
    let ctx = unsafe { ctx_mut(user) };
    let raw = unsafe { &*addr };
    let fa = FastAddr::from_bytes(raw);
    let slot_idx = state_code_cache_slot(fa);
    if !ctx.has_accessed_tracker {
        #[expect(clippy::indexing_slicing, reason = "masked to STATE_CODE_CACHE_SLOTS")]
        let entry = ctx.scratch.code_cache[slot_idx];
        if entry.matches(ctx.scratch.code_cache_gen, fa) {
            return entry.len;
        }
    }
    state_get_code_size_miss(ctx, fa, raw, slot_idx)
}

#[expect(unsafe_code, reason = "FFI callback")]
unsafe extern "C" fn state_get_code_hash_cb(user: P, addr: *const [u8; 20], out: *mut [u8; 32]) {
    let ctx = unsafe { ctx_mut(user) };
    #[expect(clippy::expect_used, reason = "Never unwind across C FFI")]
    let account = ctx
        .load_account_ro(Address::from(unsafe { *addr }))
        .expect("EVMC client database error");
    unsafe {
        *out = if account.is_empty() {
            [0; 32]
        } else {
            account.info.code_hash.0
        };
    }
}

#[expect(unsafe_code, reason = "FFI callback")]
unsafe extern "C" fn state_copy_code_cb(
    user: P,
    addr: *const [u8; 20],
    offset: usize,
    buf: *mut u8,
    size: usize,
) -> usize {
    let ctx = unsafe { ctx_mut(user) };
    let raw = unsafe { &*addr };
    let fa = FastAddr::from_bytes(raw);
    if !ctx.has_accessed_tracker {
        let slot_idx = state_code_cache_slot(fa);
        #[expect(clippy::indexing_slicing, reason = "masked to STATE_CODE_CACHE_SLOTS")]
        let entry = ctx.scratch.code_cache[slot_idx];
        if entry.matches(ctx.scratch.code_cache_gen, fa) {
            let n = entry.len.saturating_sub(offset).min(size);
            if n > 0 {
                unsafe { std::ptr::copy_nonoverlapping(entry.ptr.add(offset), buf, n) };
            }
            return n;
        }
    }
    let address = Address::from(*raw);
    #[expect(clippy::expect_used, reason = "Never unwind across C FFI")]
    let code_hash = ctx
        .load_account_ro(address)
        .expect("EVMC client database error")
        .info
        .code_hash;
    if code_hash == *ethrex_common::constants::EMPTY_KECCAK_HASH {
        return 0;
    }
    #[expect(clippy::expect_used, reason = "Never unwind across C FFI")]
    let code = ctx
        .vm
        .db
        .get_code(code_hash)
        .expect("EVMC client database error")
        .code();
    let n = code.len().saturating_sub(offset).min(size);
    if n > 0 {
        unsafe { std::ptr::copy_nonoverlapping(code.as_ptr().add(offset), buf, n) };
    }
    n
}

#[expect(unsafe_code, reason = "FFI callback")]
unsafe extern "C" fn state_selfdestruct_cb(
    user: P,
    addr: *const [u8; 20],
    beneficiary: *const [u8; 20],
) -> i32 {
    let ctx = unsafe { ctx_mut(user) };
    ctx.scratch.slot_ptrs_len = 0;
    let from = Address::from(unsafe { *addr });
    let to = Address::from(unsafe { *beneficiary });
    #[expect(clippy::expect_used, reason = "Never unwind across C FFI")]
    let balance = ctx
        .load_account_ro(from)
        .expect("EVMC client database error")
        .info
        .balance;
    if !balance.is_zero() {
        #[expect(clippy::expect_used, reason = "Never unwind across C FFI")]
        ctx.transfer(from, to, balance)
            .expect("EVMC client database error");
    }
    if ctx.is_account_created(&from) {
        #[expect(clippy::expect_used, reason = "Never unwind across C FFI")]
        let acc = ctx
            .get_account_mut_journaled(from)
            .expect("EVMC client database error");
        acc.info.balance = U256::zero();
        if ctx.has_bal
            && let Some(recorder) = ctx.vm.db.bal_recorder.as_mut()
        {
            recorder.record_balance_change(from, U256::zero());
        }
        return i32::from(ctx.add_selfdestruct(from));
    }
    0
}

#[expect(unsafe_code, reason = "FFI callback")]
unsafe extern "C" fn state_get_block_hash_cb(user: P, number: i64, out: *mut [u8; 32]) {
    let ctx = unsafe { ctx_mut(user) };
    if let Ok(num) = u64::try_from(number)
        && num < ctx.vm.env.block_number
        && ctx.vm.env.block_number.saturating_sub(num) <= 256
    {
        #[expect(clippy::expect_used, reason = "Never unwind across C FFI")]
        let h = ctx
            .vm
            .db
            .store
            .get_block_hash(num)
            .expect("EVMC client database error")
            .0;
        unsafe { *out = h };
    }
}

#[expect(unsafe_code, reason = "FFI callback")]
unsafe extern "C" fn state_emit_log_cb(
    user: P,
    addr: *const [u8; 20],
    data: *const u8,
    data_size: usize,
    topics_ptr: *const u8,
    topics_count: usize,
) {
    let ctx = unsafe { ctx_mut(user) };
    let topics = if topics_count == 0 {
        Vec::new()
    } else {
        let mut v = Vec::with_capacity(topics_count);
        let raw = unsafe { std::slice::from_raw_parts(topics_ptr.cast::<[u8; 32]>(), topics_count) };
        for word in raw {
            v.push(H256(*word));
        }
        v
    };
    let log_data = if data_size == 0 {
        Bytes::new()
    } else {
        Bytes::copy_from_slice(unsafe { state_bytes(data, data_size) })
    };
    ctx.vm.substate.logs.push(Log {
        address: Address::from(unsafe { *addr }),
        topics: topics.into(),
        data: log_data,
    });
}

#[expect(unsafe_code, reason = "FFI callback")]
unsafe extern "C" fn state_get_transient_cb(
    user: P,
    addr: *const [u8; 20],
    key: *const [u8; 32],
    out: *mut [u8; 32],
) {
    let ctx = unsafe { ctx_mut(user) };
    let a = unsafe { *addr };
    let k = unsafe { *key };
    if let Some(ov) = ctx.scratch.overflow.as_deref() {
        if ctx.scratch.transient_using_map {
            if let Some(&v) = ov.transient_map.get(&(a, k)) {
                unsafe { *out = v };
                return;
            }
        } else {
            for &(ea, ek, ev) in &ov.transient_vec {
                if ek == k && ea == a {
                    unsafe { *out = ev };
                    return;
                }
            }
        }
    }
    let v = ctx
        .vm
        .substate
        .get_transient(&Address::from(a), &U256::from_big_endian(&k));
    if !v.is_zero() {
        unsafe { *out = v.to_big_endian() };
    }
}

#[expect(unsafe_code, reason = "FFI callback")]
unsafe extern "C" fn state_set_transient_cb(
    user: P,
    addr: *const [u8; 20],
    key: *const [u8; 32],
    val: *const [u8; 32],
) {
    let ctx = unsafe { ctx_mut(user) };
    ctx.scratch.dirty_bits |= DIRTY_RARE;
    let a = unsafe { *addr };
    let k = unsafe { *key };
    let v = unsafe { *val };
    let using_map = ctx.scratch.transient_using_map;
    let ov = ctx.scratch.overflow_mut();
    if using_map {
        let prev = ov.transient_map.insert((a, k), v);
        ov.transient_undo.push((a, k, prev));
        return;
    }
    for entry in &mut ov.transient_vec {
        if entry.1 == k && entry.0 == a {
            let prev = entry.2;
            entry.2 = v;
            ov.transient_undo.push((a, k, Some(prev)));
            return;
        }
    }
    ov.transient_undo.push((a, k, None));
    ov.transient_vec.push((a, k, v));
    if ov.transient_vec.len() > STATE_SMALL_TRANSIENT_LIMIT {
        ov.transient_map.reserve(ov.transient_vec.len());
        for &(ea, ek, ev) in &ov.transient_vec {
            ov.transient_map.insert((ea, ek), ev);
        }
        ov.transient_vec.clear();
        ctx.scratch.transient_using_map = true;
    }
}

static STATE_VTABLE: StateVtable = StateVtable {
    wb_load: state_wb_load,
    wb_apply: state_wb_apply,
    call: state_call_cb,
    tx_context: state_tx_cb,
    access_account: state_access_account_cb,
    account_exists: state_account_exists_cb,
    get_balance: state_get_balance_cb,
    get_code_size: state_get_code_size_cb,
    get_code_hash: state_get_code_hash_cb,
    copy_code: state_copy_code_cb,
    selfdestruct: state_selfdestruct_cb,
    get_block_hash: state_get_block_hash_cb,
    emit_log: state_emit_log_cb,
    get_transient: state_get_transient_cb,
    set_transient: state_set_transient_cb,
    get_storage: None,
    set_storage: None,
    access_storage: None,
};

impl VM<'_> {
    fn state_frame(&mut self) -> Result<(ContextResult, i64), VMError> {
        let is_create = self.current_call_frame.is_create;
        let is_static = self.current_call_frame.is_static;
        let depth = self.current_call_frame.depth;
        let gas_limit = self.current_call_frame.gas_limit;
        let gas_remaining = self.current_call_frame.gas_remaining;
        let to = self.current_call_frame.to;
        let msg_sender = self.current_call_frame.msg_sender;
        let code_address = self.current_call_frame.code_address;
        let value_be = if self.current_call_frame.msg_value.is_zero() {
            [0u8; 32]
        } else {
            self.current_call_frame.msg_value.to_big_endian()
        };
        let code_slice = self.current_call_frame.bytecode.code();
        let code_ptr = if code_slice.is_empty() {
            std::ptr::null()
        } else {
            code_slice.as_ptr()
        };
        let code_len = code_slice.len();

        let owned_input_guard: Option<Bytes>;
        let (input_ptr, input_len) = match &self.current_call_frame.calldata {
            CallData::Owned(b) => {
                owned_input_guard = None;
                if b.is_empty() {
                    (std::ptr::null(), 0)
                } else {
                    (b.as_ptr(), b.len())
                }
            }
            CallData::CallerMemory(_) => {
                let b = self.current_call_frame.calldata.to_bytes()?;
                let pair = if b.is_empty() {
                    (std::ptr::null(), 0)
                } else {
                    (b.as_ptr(), b.len())
                };
                owned_input_guard = Some(b);
                pair
            }
        };

        let mut m = StateMsg {
            kind: if is_create { 3 } else { 0 },
            flags: i32::from(is_static),
            depth: i32::try_from(depth).map_err(|_| InternalError::Overflow)?,
            gas: gas_remaining,
            recipient: to.0,
            sender: msg_sender.0,
            input: input_ptr,
            len: input_len,
            value: value_be,
            salt: [0; 32],
            target: code_address.0,
            code: code_ptr,
            size: code_len,
        };
        let mut r = StateRet::default();

        let has_bal = self.db.bal_recorder.is_some();
        let has_precompile_moves = self.db.precompile_moves.is_some();
        let has_accessed_tracker = self.db.accessed_accounts.is_some();
        let has_initial_slots = state_substate_has_slots(&self.substate);
        let preserve_backup = self.preserve_top_level_backup;

        STATE_SCRATCH.with(|cell| {
            let mut scratch_guard = cell.borrow_mut();
            scratch_guard.reset();
            #[expect(clippy::as_conversions, reason = "logs len fits in u32")]
            let top_logs_len = self.substate.logs.len() as u32;
            let mut ctx = StateCtx {
                vm: self,
                scratch: &mut scratch_guard,
                cur_to_fa: FastAddr::from_bytes(&to.0),
                cur_acc_ptr: std::ptr::null_mut(),
                cur_acc_map_len: 0,
                cur_is_static: is_static,
                has_bal,
                has_precompile_moves,
                has_accessed_tracker,
                has_initial_slots,
                cur_depth: depth,
            };
            let top_cp = StateCheckpoint {
                acct_undo_len: 0,
                slot_undo_len: 0,
                warm_addrs_len: 0,
                warm_slots_len: 0,
                logs_len: top_logs_len,
                rare_idx: u32::MAX,
            };

            #[expect(unsafe_code, reason = "FFI call to c-stateful bridge")]
            unsafe {
                state_run_v2(
                    std::ptr::from_mut(&mut ctx).cast(),
                    &STATE_VTABLE,
                    STATE_EVMC_OSAKA,
                    &mut m,
                    &mut r,
                );
            }
            drop(owned_input_guard);

            if r.status == 0 {
                if is_create {
                    #[expect(unsafe_code, reason = "FFI output slice")]
                    let out_slice = unsafe { state_bytes(r.data, r.len) };
                    let out_len = out_slice.len();
                    let create_err: Option<ExceptionalHalt> = if out_slice
                        .first()
                        .is_some_and(|&b| b == crate::constants::EOF_PREFIX)
                    {
                        Some(ExceptionalHalt::InvalidContractPrefix)
                    } else if u64::try_from(out_len).unwrap_or(u64::MAX)
                        > crate::constants::MAX_CODE_SIZE
                    {
                        Some(ExceptionalHalt::ContractOutputTooBig)
                    } else {
                        let deposit_gas = u64::try_from(out_len)
                            .ok()
                            .and_then(|l| l.checked_mul(crate::gas_cost::CODE_DEPOSIT_COST));
                        let rem = deposit_gas.and_then(|dg| {
                            i64::try_from(dg)
                                .ok()
                                .and_then(|dgi| r.left.checked_sub(dgi))
                        });
                        match rem {
                            Some(left) if left >= 0 => {
                                r.left = left;
                                None
                            }
                            _ => Some(ExceptionalHalt::OutOfGas),
                        }
                    };

                    if let Some(halt) = create_err {
                        if !r.release.is_null() {
                            #[expect(unsafe_code, reason = "FFI release")]
                            unsafe {
                                state_free(&mut r);
                            }
                        }
                        if preserve_backup {
                            ctx.flush_backup_into_top_frame();
                        }
                        ctx.rollback(top_cp, false);
                        ctx.vm.current_call_frame.gas_remaining = 0;
                        return Ok((
                            ContextResult {
                                result: TxResult::Revert(halt.into()),
                                gas_used: gas_limit,
                                gas_spent: gas_limit,
                                output: Bytes::new(),
                            },
                            0,
                        ));
                    }

                    let output = if out_slice.is_empty() {
                        Bytes::new()
                    } else {
                        Bytes::copy_from_slice(out_slice)
                    };
                    if !r.release.is_null() {
                        #[expect(unsafe_code, reason = "FFI release")]
                        unsafe {
                            state_free(&mut r);
                        }
                    }
                    let deployed = if output.is_empty() {
                        Code::default()
                    } else {
                        Code::from_bytecode(output.clone(), ctx.vm.crypto)
                    };
                    ctx.update_bytecode(to, deployed)?;
                    if let Some(ov) = ctx.scratch.overflow.as_deref()
                        && !ov.selfdestruct_addrs.is_empty()
                    {
                        for &addr in &ov.selfdestruct_addrs {
                            ctx.vm.substate.selfdestruct_set.insert(addr);
                        }
                    }
                    if preserve_backup {
                        ctx.flush_backup_into_top_frame();
                        ctx.flush_substate_for_preserved_backup();
                    }
                    ctx.vm.current_call_frame.gas_remaining = r.left;
                    let gas_rem_u64 = u64::try_from(r.left).map_err(|_| InternalError::Underflow)?;
                    let gas_used = gas_limit
                        .checked_sub(gas_rem_u64)
                        .ok_or(InternalError::Underflow)?;
                    return Ok((
                        ContextResult {
                            result: TxResult::Success,
                            gas_used,
                            gas_spent: gas_used,
                            output,
                        },
                        r.refund,
                    ));
                }

                // Hot path: top-level CALL succeeded.
                let output = if r.len == 0 {
                    Bytes::new()
                } else {
                    #[expect(unsafe_code, reason = "FFI output slice")]
                    Bytes::copy_from_slice(unsafe { state_bytes(r.data, r.len) })
                };
                if !r.release.is_null() {
                    #[expect(unsafe_code, reason = "FFI release")]
                    unsafe {
                        state_free(&mut r);
                    }
                }
                if let Some(ov) = ctx.scratch.overflow.as_deref()
                    && !ov.selfdestruct_addrs.is_empty()
                {
                    for &addr in &ov.selfdestruct_addrs {
                        ctx.vm.substate.selfdestruct_set.insert(addr);
                    }
                }
                if preserve_backup {
                    ctx.flush_backup_into_top_frame();
                    ctx.flush_substate_for_preserved_backup();
                }
                ctx.vm.current_call_frame.gas_remaining = r.left;
                let gas_rem_u64 = u64::try_from(r.left).map_err(|_| InternalError::Underflow)?;
                let gas_used = gas_limit
                    .checked_sub(gas_rem_u64)
                    .ok_or(InternalError::Underflow)?;
                return Ok((
                    ContextResult {
                        result: TxResult::Success,
                        gas_used,
                        gas_spent: gas_used,
                        output,
                    },
                    r.refund,
                ));
            }

            // Top-level REVERT or ExceptionalHalt.
            let output = if r.status == 2 && r.len != 0 {
                #[expect(unsafe_code, reason = "FFI output slice")]
                Bytes::copy_from_slice(unsafe { state_bytes(r.data, r.len) })
            } else {
                Bytes::new()
            };
            if !r.release.is_null() {
                #[expect(unsafe_code, reason = "FFI release")]
                unsafe {
                    state_free(&mut r);
                }
            }
            if preserve_backup {
                ctx.flush_backup_into_top_frame();
            }
            ctx.rollback(top_cp, false);
            let final_left = if r.status == 2 { r.left } else { 0 };
            ctx.vm.current_call_frame.gas_remaining = final_left;
            let gas_rem_u64 = u64::try_from(final_left).map_err(|_| InternalError::Underflow)?;
            let gas_used = gas_limit
                .checked_sub(gas_rem_u64)
                .ok_or(InternalError::Underflow)?;
            let err: VMError = match r.status {
                2 => VMError::RevertOpcode,
                3 => ExceptionalHalt::OutOfGas.into(),
                4 | 5 => ExceptionalHalt::InvalidOpcode.into(),
                6 => ExceptionalHalt::StackOverflow.into(),
                7 => ExceptionalHalt::StackUnderflow.into(),
                8 => ExceptionalHalt::InvalidJump.into(),
                9 => ExceptionalHalt::OutOfBounds.into(),
                11 => ExceptionalHalt::OpcodeNotAllowedInStaticContext.into(),
                s => {
                    #[expect(clippy::panic, reason = "Unsupported EVMC halt is fatal")]
                    {
                        panic!("unsupported EVMC halt {s}")
                    }
                }
            };
            Ok((
                ContextResult {
                    result: TxResult::Revert(err),
                    gas_used,
                    gas_spent: gas_used,
                    output,
                },
                0,
            ))
        })
    }
}

impl<'a> VM<'a> {
    #[allow(clippy::too_many_arguments)]
    #[inline(always)]
    fn state_new_fast_l1_bpo2(
        env: Environment,
        db: &'a mut GeneralizedDatabase,
        tx: &'a Transaction,
        tracer: LevmCallTracer,
        vm_type: VMType,
        crypto: &'a dyn Crypto,
        stateless_validator: Option<&'a dyn crate::StatelessValidator>,
        root_stack: Stack,
        root_memory: Memory,
    ) -> Self {
        db.tx_backup = None;
        let callee = match tx.to() {
            ethrex_common::types::TxKind::Call(a) => a,
            ethrex_common::types::TxKind::Create => Address::default(),
        };
        let seed = state_empty_seed();
        let substate = Substate {
            parent: None,
            fork: Fork::BPO2,
            selfdestruct_set: FxHashSet::default(),
            accessed_addresses: AccessedAddresses::with_hasher(seed.clone()),
            accessed_storage_slots: AccessedStorageSlots::with_hasher(seed.clone()),
            created_accounts: FxHashSet::default(),
            refunded_gas: 0,
            transient_storage: TransientStorage::with_hasher(seed.clone()),
            logs: Vec::new(),
        };
        let prep_region_backup_marker = PrepareRegionBackupMarker {
            accounts: SeededHashSet::with_hasher(seed.clone()),
            storage: SeededHashSet::with_hasher(seed.clone()),
            code_hashes_len: 0,
            entry_state: SeededHashMap::with_hasher(seed.clone()),
            bal_checkpoint: None,
        };
        let call_frame_backup = crate::call_frame::CallFrameBackup {
            original_accounts_info: SeededHashMap::with_hasher(seed.clone()),
            original_account_storage_slots: SeededHashMap::with_hasher(seed.clone()),
            bal_checkpoint: None,
            inserted_code_hashes: Vec::new(),
        };
        #[expect(clippy::as_conversions, reason = "remaining gas conversion")]
        let gas_remaining = env.gas_limit as i64;
        let current_call_frame = CallFrame {
            gas_limit: env.gas_limit,
            gas_remaining,
            msg_sender: env.origin,
            to: callee,
            code_address: Address::default(),
            bytecode: Code::default(),
            msg_value: tx.value(),
            calldata: CallData::default(),
            is_static: false,
            depth: 0,
            should_transfer_value: true,
            is_create: false,
            ret_offset: 0,
            ret_size: 0,
            stack: root_stack,
            memory: root_memory,
            call_frame_backup,
            output: Bytes::default(),
            pc: 0,
            sub_return_data: Bytes::default(),
            state_gas_used_at_entry: 0,
            frame_state_gas_spilled: 0,
            target_alive: false,
            new_account_state_gas_charged: false,
        };
        #[allow(unused_mut)]
        let mut vm = Self {
            call_frames: Vec::new(),
            substate,
            db,
            tx,
            hooks: Vec::new(),
            storage_original_values: SeededHashMap::with_hasher(seed),
            tracer,
            opcode_tracer: LevmOpcodeTracer::disabled(),
            validation_observer: ValidationObserver::disabled(),
            debug_mode: DebugMode::disabled(),
            stack_pool: Vec::new(),
            initcode_pool: Vec::new(),
            vm_type,
            preserve_top_level_backup: false,
            state_gas_used: 0,
            state_gas_reservoir: 0,
            state_gas_reservoir_initial: 0,
            state_gas_spill: 0,
            cost_per_state_byte: 0,
            state_gas_new_account: 0,
            state_gas_storage_set: 0,
            state_gas_auth_base: 0,
            intrinsic_state_gas: 0,
            value_new_account_charged: false,
            prep_baseline_state_gas: 0,
            prep_baseline_reservoir: 0,
            prep_baseline_state_gas_spill: 0,
            prep_region_backup_marker,
            pending_prep_oog: false,
            current_call_frame,
            env,
            validate_base_fee: true,
            frame_tx_context: None,
            opcode_table: VM::build_opcode_table(Fork::BPO2),
            crypto,
            stateless_validator,
            state_fast_clean: true,
        };
        #[cfg(feature = "debug")]
        {
            vm.debug_mode.enabled = true;
            vm.state_fast_clean = false;
        }
        vm
    }

    #[cold]
    #[inline(never)]
    fn state_materialize_deferred(&mut self) {
        self.state_fast_clean = false;
        if self.substate.accessed_addresses.is_empty() && self.substate.parent.is_none() {
            self.substate.accessed_addresses.insert(self.env.origin);
            if self.env.config.fork >= Fork::Shanghai {
                self.substate.accessed_addresses.insert(self.env.coinbase);
            }
            self.substate
                .accessed_addresses
                .insert(self.current_call_frame.to);
        }
        if self.current_call_frame.calldata.is_empty() && !self.tx.data().is_empty() {
            self.current_call_frame.calldata = self.tx.data().clone().into();
        }
    }

    /// Direct L1 BPO2 CALL transaction fast path for Guillotine mode.
    /// Runs every consensus validation in exact spec order before mutating sender state,
    /// borrows top-level bytecode directly from `db.codes` without cloning `Code`,
    /// executes via `state_run_v2` (zero fallback), and finalizes directly without
    /// `CallFrameBackup` or `DefaultHook` dynamic dispatch.
    fn state_execute_bpo2_fast(&mut self) -> Result<ExecutionReport, VMError> {
        use crate::constants::TX_BASE_COST;
        use crate::errors::TxValidationError;
        use crate::gas_cost::{STANDARD_TOKEN_COST, TOTAL_COST_FLOOR_PER_TOKEN};

        let sender = self.env.origin;
        let to = self.current_call_frame.to;
        let gas_limit = self.env.gas_limit;
        let value = self.current_call_frame.msg_value;
        let value_nonzero = !value.is_zero();
        let calldata: &[u8] = self.tx.data().as_ref();

        // Load sender account pointer once (read-only until all validations pass).
        // `current_accounts_state` only inserts during a tx, never removes/clears, so
        // `sender_ptr` stays valid as long as `current_accounts_state.len() == sender_accts_len`.
        let sender_ptr: *mut LevmAccount =
            if let Some(acc) = self.db.current_accounts_state.get_mut(&sender) {
                std::ptr::from_mut(acc)
            } else {
                let _ = self.db.get_account(sender)?;
                std::ptr::from_mut(
                    self.db
                        .current_accounts_state
                        .get_mut(&sender)
                        .ok_or(InternalError::AccountNotFound)?,
                )
            };
        let sender_accts_len = self.db.current_accounts_state.len();
        #[expect(
            unsafe_code,
            reason = "sender_ptr valid while current_accounts_state length unchanged"
        )]
        let (sender_balance, sender_nonce, sender_code_hash) = unsafe {
            let acc = &*sender_ptr;
            (acc.info.balance, acc.info.nonce, acc.info.code_hash)
        };

        // Intrinsic gas + EIP-7623 calldata floor (computed once, reused in finalization).
        let calldata_cost = if calldata.is_empty() {
            0u64
        } else {
            crate::gas_cost::tx_calldata(calldata)?
        };
        let regular_intrinsic = TX_BASE_COST
            .checked_add(calldata_cost)
            .ok_or(ExceptionalHalt::OutOfGas)?;
        let floor_gas = (calldata_cost / STANDARD_TOKEN_COST)
            .checked_mul(TOTAL_COST_FLOOR_PER_TOKEN)
            .and_then(|v| v.checked_add(TX_BASE_COST))
            .ok_or(InternalError::Overflow)?;

        if gas_limit < regular_intrinsic {
            return Err(TxValidationError::IntrinsicGasTooLow.into());
        }
        if gas_limit < floor_gas {
            return Err(TxValidationError::IntrinsicGasBelowFloorGasCost.into());
        }
        if !self.env.disable_gas_allowance_check
            && self.tx.gas_limit() > crate::constants::POST_OSAKA_GAS_LIMIT_CAP
        {
            return Err(VMError::TxValidation(
                TxValidationError::TxMaxGasLimitExceeded {
                    tx_hash: self.tx.hash(self.crypto),
                    tx_gas_limit: self.tx.gas_limit(),
                },
            ));
        }

        // (1) GASLIMIT_PRICE_PRODUCT_OVERFLOW
        let gaslimit_price_product = state_mul_u256_u64(self.env.gas_price, gas_limit)
            .ok_or(TxValidationError::GasLimitPriceProductOverflow)?;

        // (2)-(3) validate_sender_balance + deduct_caller (pure checks before any mutation)
        let max_fee = self.env.tx_max_fee_per_gas.unwrap_or(self.env.gas_price);
        let up_front_cost = if !self.env.disable_balance_check {
            let gas_fee_for_valid_tx = if self.env.tx_max_fee_per_gas.is_some() {
                state_mul_u256_u64(max_fee, gas_limit)
                    .ok_or(TxValidationError::GasLimitPriceProductOverflow)?
            } else {
                gaslimit_price_product
            };
            let balance_for_valid_tx = state_u256_add(gas_fee_for_valid_tx, value)
                .ok_or(TxValidationError::InsufficientAccountFunds)?;
            if sender_balance < balance_for_valid_tx {
                return Err(TxValidationError::InsufficientAccountFunds.into());
            }
            let blob_gas_cost = if self.env.tx_blob_hashes.is_empty() {
                U256::zero()
            } else {
                let blobhash_amount = u64::try_from(self.env.tx_blob_hashes.len())
                    .map_err(|_| InternalError::TypeConversion)?;
                let blob_gas_used = blobhash_amount
                    .checked_mul(crate::gas_cost::BLOB_GAS_PER_BLOB)
                    .unwrap_or_default();
                state_mul_u256_u64(self.env.base_blob_fee_per_gas, blob_gas_used)
                    .ok_or(InternalError::Overflow)?
            };
            let ufc = state_u256_add(gaslimit_price_product, value)
                .and_then(|v| state_u256_add(v, blob_gas_cost))
                .ok_or(TxValidationError::InsufficientAccountFunds)?;
            if sender_balance < ufc {
                return Err(TxValidationError::InsufficientAccountFunds.into());
            }
            ufc
        } else {
            U256::zero()
        };

        // (4) INSUFFICIENT_MAX_FEE_PER_GAS
        if self.validate_base_fee && max_fee < self.env.base_fee_per_gas {
            return Err(TxValidationError::InsufficientMaxFeePerGas.into());
        }

        // (7) NONCE_IS_MAX + NonceMismatch
        let new_nonce = sender_nonce
            .checked_add(1)
            .ok_or(TxValidationError::NonceIsMax)?;
        if !self.env.disable_nonce_check && sender_nonce != self.env.tx_nonce {
            return Err(TxValidationError::NonceMismatch {
                expected: sender_nonce,
                actual: self.env.tx_nonce,
            }
            .into());
        }

        // (8) PRIORITY_GREATER_THAN_MAX_FEE_PER_GAS
        if let (Some(tx_max_priority_fee), Some(tx_max_fee_per_gas)) = (
            self.env.tx_max_priority_fee_per_gas,
            self.env.tx_max_fee_per_gas,
        ) && tx_max_priority_fee > tx_max_fee_per_gas
        {
            return Err(TxValidationError::PriorityGreaterThanMaxFeePerGas {
                priority_fee: tx_max_priority_fee,
                max_fee_per_gas: tx_max_fee_per_gas,
            }
            .into());
        }

        // (9) SENDER_NOT_EOA
        if !self.env.disable_sender_eoa_check
            && sender_code_hash != *ethrex_common::constants::EMPTY_KECCAK_HASH
        {
            let code = self.db.get_code(sender_code_hash)?;
            crate::hooks::default_hook::validate_sender(sender, code.code())?;
        }

        // (10) GAS_ALLOWANCE_EXCEEDED
        if !self.env.disable_gas_allowance_check && gas_limit > self.env.block_gas_limit {
            return Err(TxValidationError::GasAllowanceExceeded {
                block_gas_limit: self.env.block_gas_limit,
                tx_gas_limit: gas_limit,
            }
            .into());
        }

        // All tx validations succeeded: commit sender upfront deduction + nonce bump directly.
        debug_assert_eq!(self.db.current_accounts_state.len(), sender_accts_len);
        #[expect(
            unsafe_code,
            reason = "sender_ptr valid: current_accounts_state unmodified during validation"
        )]
        unsafe {
            let acc = &mut *sender_ptr;
            if !up_front_cost.is_zero() {
                acc.info.balance = state_u256_sub(acc.info.balance, up_front_cost)
                    .ok_or(TxValidationError::InsufficientAccountFunds)?;
            }
            acc.info.nonce = new_nonce;
            acc.mark_modified();
        }

        let exec_gas_u64 = gas_limit
            .checked_sub(regular_intrinsic)
            .ok_or(InternalError::Underflow)?;
        let exec_gas_i64 = i64::try_from(exec_gas_u64).map_err(|_| InternalError::Overflow)?;
        self.current_call_frame.gas_remaining = exec_gas_i64;

        // Transfer value (if nonzero) and read recipient code hash in a single lookup.
        let (to_acc_ptr, to_code_hash): (*mut LevmAccount, H256) = if to == sender {
            #[expect(
                unsafe_code,
                reason = "sender_ptr valid while current_accounts_state unchanged"
            )]
            let acc = unsafe { &mut *sender_ptr };
            if value_nonzero {
                acc.info.balance = state_u256_add(acc.info.balance, value)
                    .ok_or(InternalError::Overflow)?;
                acc.mark_modified();
            }
            (sender_ptr, acc.info.code_hash)
        } else if let Some(acc) = self.db.current_accounts_state.get_mut(&to) {
            if value_nonzero {
                acc.info.balance = state_u256_add(acc.info.balance, value)
                    .ok_or(InternalError::Overflow)?;
                acc.mark_modified();
            }
            (std::ptr::from_mut(acc), acc.info.code_hash)
        } else {
            let acc = if value_nonzero {
                let a = self.db.get_account_mut(to)?;
                a.info.balance = state_u256_add(a.info.balance, value)
                    .ok_or(InternalError::Overflow)?;
                a
            } else {
                let _ = self.db.get_account(to)?;
                self.db
                    .current_accounts_state
                    .get_mut(&to)
                    .ok_or(InternalError::AccountNotFound)?
            };
            (std::ptr::from_mut(acc), acc.info.code_hash)
        };
        let to_accts_len = self.db.current_accounts_state.len();

        // Resolve bytecode slice directly from `db.codes` (zero `Code::clone`),
        // following EIP-7702 delegation if present.
        let mut code_address = to;
        let (code_ptr, code_len) = if to_code_hash == *ethrex_common::constants::EMPTY_KECCAK_HASH {
            (std::ptr::null(), 0usize)
        } else {
            let code_slice = if let Some(c) = self.db.codes.get(&to_code_hash) {
                c.code()
            } else {
                self.db.get_code(to_code_hash)?.code()
            };
            if ethrex_common::types::is_eip7702_delegation(code_slice) {
                #[expect(clippy::indexing_slicing, reason = "delegation length verified == 23")]
                let auth_addr = Address::from_slice(&code_slice[3..23]);
                code_address = auth_addr;
                let auth_code_hash = if let Some(a) = self.db.current_accounts_state.get(&auth_addr)
                {
                    a.info.code_hash
                } else {
                    self.db.get_account(auth_addr)?.info.code_hash
                };
                if auth_code_hash == *ethrex_common::constants::EMPTY_KECCAK_HASH {
                    (std::ptr::null(), 0usize)
                } else {
                    let s = if let Some(c) = self.db.codes.get(&auth_code_hash) {
                        c.code()
                    } else {
                        self.db.get_code(auth_code_hash)?.code()
                    };
                    if s.is_empty() {
                        (std::ptr::null(), 0usize)
                    } else {
                        (s.as_ptr(), s.len())
                    }
                }
            } else if code_slice.is_empty() {
                (std::ptr::null(), 0usize)
            } else {
                (code_slice.as_ptr(), code_slice.len())
            }
        };
        self.current_call_frame.code_address = code_address;

        let to_fa = FastAddr::from_bytes(&to.0);
        let (tx_result, gas_used_pre_refund, raw_refund, output): (TxResult, u64, u64, Bytes) =
            if to_fa.is_bpo2_precompile() {
                let mut gas_rem = exec_gas_u64;
                let precompile_res = precompiles::execute_precompile(
                    code_address,
                    calldata,
                    &mut gas_rem,
                    Fork::BPO2,
                    self.db.store.precompile_cache(),
                    self.crypto,
                    self.stateless_validator,
                );
                let ctx_res = Self::handle_precompile_result(precompile_res, gas_limit, gas_rem)?;
                #[expect(clippy::as_conversions, reason = "remaining gas conversion")]
                {
                    self.current_call_frame.gas_remaining = gas_rem as i64;
                }
                (ctx_res.result, ctx_res.gas_used, 0u64, ctx_res.output)
            } else if code_len == 0 {
                (TxResult::Success, regular_intrinsic, 0u64, Bytes::new())
            } else {
                let value_be = if value_nonzero {
                    value.to_big_endian()
                } else {
                    [0u8; 32]
                };
                let (input_ptr, input_len) = if calldata.is_empty() {
                    (std::ptr::null(), 0usize)
                } else {
                    (calldata.as_ptr(), calldata.len())
                };
                let mut m = StateMsg {
                    kind: 0,
                    flags: 0,
                    depth: 0,
                    gas: exec_gas_i64,
                    recipient: to.0,
                    sender: sender.0,
                    input: input_ptr,
                    len: input_len,
                    value: value_be,
                    salt: [0; 32],
                    target: code_address.0,
                    code: code_ptr,
                    size: code_len,
                };
                let mut r = StateRet::default();
                #[expect(clippy::as_conversions, reason = "account count << u32::MAX")]
                let (cur_acc_ptr, cur_acc_map_len) =
                    if self.db.current_accounts_state.len() == to_accts_len {
                        (to_acc_ptr, to_accts_len as u32)
                    } else {
                        (std::ptr::null_mut(), 0u32)
                    };

                STATE_SCRATCH.with(|cell| -> Result<(TxResult, u64, u64, Bytes), VMError> {
                    let mut scratch_guard = cell.borrow_mut();
                    scratch_guard.reset();
                    let mut ctx = StateCtx {
                        vm: self,
                        scratch: &mut scratch_guard,
                        cur_to_fa: to_fa,
                        cur_acc_ptr,
                        cur_acc_map_len,
                        cur_is_static: false,
                        has_bal: false,
                        has_precompile_moves: false,
                        has_accessed_tracker: false,
                        has_initial_slots: false,
                        cur_depth: 0,
                    };
                    let top_cp = StateCheckpoint {
                        acct_undo_len: 0,
                        slot_undo_len: 0,
                        warm_addrs_len: 0,
                        warm_slots_len: 0,
                        logs_len: 0,
                        rare_idx: u32::MAX,
                    };

                    #[expect(unsafe_code, reason = "FFI call to c-stateful bridge")]
                    unsafe {
                        state_run_v2(
                            std::ptr::from_mut(&mut ctx).cast(),
                            &STATE_VTABLE,
                            STATE_EVMC_OSAKA,
                            &mut m,
                            &mut r,
                        );
                    }

                    if r.status == 0 {
                        let output = if r.len == 0 {
                            Bytes::new()
                        } else {
                            #[expect(unsafe_code, reason = "FFI output slice")]
                            Bytes::copy_from_slice(unsafe { state_bytes(r.data, r.len) })
                        };
                        if !r.release.is_null() {
                            #[expect(unsafe_code, reason = "FFI release")]
                            unsafe {
                                state_free(&mut r);
                            }
                        }
                        if let Some(ov) = ctx.scratch.overflow.as_deref()
                            && !ov.selfdestruct_addrs.is_empty()
                        {
                            for &sd_addr in &ov.selfdestruct_addrs {
                                let acc = ctx.vm.db.get_account_mut(sd_addr)?;
                                *acc = LevmAccount::default();
                                acc.mark_destroyed();
                            }
                        }
                        ctx.vm.current_call_frame.gas_remaining = r.left;
                        let gas_rem_u64 =
                            u64::try_from(r.left).map_err(|_| InternalError::Underflow)?;
                        let gas_used = gas_limit
                            .checked_sub(gas_rem_u64)
                            .ok_or(InternalError::Underflow)?;
                        let refund_u64 = 0u64
                            .checked_add_signed(r.refund)
                            .ok_or(InternalError::Overflow)?;
                        return Ok((TxResult::Success, gas_used, refund_u64, output));
                    }

                    let output = if r.status == 2 && r.len != 0 {
                        #[expect(unsafe_code, reason = "FFI output slice")]
                        Bytes::copy_from_slice(unsafe { state_bytes(r.data, r.len) })
                    } else {
                        Bytes::new()
                    };
                    if !r.release.is_null() {
                        #[expect(unsafe_code, reason = "FFI release")]
                        unsafe {
                            state_free(&mut r);
                        }
                    }
                    ctx.rollback(top_cp, false);
                    let final_left = if r.status == 2 { r.left } else { 0 };
                    ctx.vm.current_call_frame.gas_remaining = final_left;
                    let gas_rem_u64 =
                        u64::try_from(final_left).map_err(|_| InternalError::Underflow)?;
                    let gas_used = gas_limit
                        .checked_sub(gas_rem_u64)
                        .ok_or(InternalError::Underflow)?;
                    let err: VMError = match r.status {
                        2 => VMError::RevertOpcode,
                        3 => ExceptionalHalt::OutOfGas.into(),
                        4 | 5 => ExceptionalHalt::InvalidOpcode.into(),
                        6 => ExceptionalHalt::StackOverflow.into(),
                        7 => ExceptionalHalt::StackUnderflow.into(),
                        8 => ExceptionalHalt::InvalidJump.into(),
                        9 => ExceptionalHalt::OutOfBounds.into(),
                        11 => ExceptionalHalt::OpcodeNotAllowedInStaticContext.into(),
                        s => {
                            #[expect(clippy::panic, reason = "Unsupported EVMC halt is fatal")]
                            {
                                panic!("unsupported EVMC halt {s}")
                            }
                        }
                    };
                    Ok((TxResult::Revert(err), gas_used, 0u64, output))
                })?
            };

        let is_success = matches!(tx_result, TxResult::Success);
        if !is_success && value_nonzero {
            if self.db.current_accounts_state.len() == to_accts_len {
                #[expect(
                    unsafe_code,
                    reason = "to_acc_ptr valid while current_accounts_state length unchanged"
                )]
                unsafe {
                    let acc = &mut *to_acc_ptr;
                    acc.info.balance = state_u256_sub(acc.info.balance, value)
                        .ok_or(InternalError::Underflow)?;
                    acc.mark_modified();
                }
            } else if let Some(acc) = self.db.current_accounts_state.get_mut(&to) {
                acc.info.balance = state_u256_sub(acc.info.balance, value)
                    .ok_or(InternalError::Underflow)?;
                acc.mark_modified();
            } else {
                let acc = self.db.get_account_mut(to)?;
                acc.info.balance = state_u256_sub(acc.info.balance, value)
                    .ok_or(InternalError::Underflow)?;
            }
            if self.db.current_accounts_state.len() == sender_accts_len {
                #[expect(
                    unsafe_code,
                    reason = "sender_ptr valid while current_accounts_state length unchanged"
                )]
                unsafe {
                    let acc = &mut *sender_ptr;
                    acc.info.balance = state_u256_add(acc.info.balance, value)
                        .ok_or(InternalError::Overflow)?;
                    acc.mark_modified();
                }
            } else if let Some(acc) = self.db.current_accounts_state.get_mut(&sender) {
                acc.info.balance = state_u256_add(acc.info.balance, value)
                    .ok_or(InternalError::Overflow)?;
                acc.mark_modified();
            } else {
                let acc = self.db.get_account_mut(sender)?;
                acc.info.balance = state_u256_add(acc.info.balance, value)
                    .ok_or(InternalError::Overflow)?;
            }
        }

        // Direct finalization: EIP-3529 refund cap, EIP-7623 floor, sender refund, coinbase fee.
        let gas_refunded = if is_success {
            raw_refund.min(gas_used_pre_refund / crate::hooks::default_hook::MAX_REFUND_QUOTIENT)
        } else {
            0u64
        };
        self.substate.refunded_gas = gas_refunded;
        let exec_gas_consumed = gas_used_pre_refund
            .checked_sub(gas_refunded)
            .ok_or(InternalError::Underflow)?;
        let gas_spent = exec_gas_consumed.max(floor_gas);

        let gas_to_return = gas_limit
            .checked_sub(gas_spent)
            .ok_or(InternalError::Underflow)?;
        let wei_return_amount = state_mul_u256_u64(self.env.gas_price, gas_to_return)
            .ok_or(InternalError::Overflow)?;
        if !wei_return_amount.is_zero() {
            if self.db.current_accounts_state.len() == sender_accts_len {
                #[expect(
                    unsafe_code,
                    reason = "sender_ptr valid while current_accounts_state length unchanged"
                )]
                unsafe {
                    let acc = &mut *sender_ptr;
                    acc.info.balance = state_u256_add(acc.info.balance, wei_return_amount)
                        .ok_or(InternalError::Overflow)?;
                    acc.mark_modified();
                }
            } else if let Some(acc) = self.db.current_accounts_state.get_mut(&sender) {
                acc.info.balance = state_u256_add(acc.info.balance, wei_return_amount)
                    .ok_or(InternalError::Overflow)?;
                acc.mark_modified();
            } else {
                let acc = self.db.get_account_mut(sender)?;
                acc.info.balance = state_u256_add(acc.info.balance, wei_return_amount)
                    .ok_or(InternalError::Overflow)?;
            }
        }

        let priority_fee_per_gas = if self.validate_base_fee {
            state_u256_sub(self.env.gas_price, self.env.base_fee_per_gas)
                .ok_or(InternalError::Underflow)?
        } else {
            self.env
                .gas_price
                .saturating_sub(self.env.base_fee_per_gas)
        };
        let coinbase_fee =
            state_mul_u256_u64(priority_fee_per_gas, gas_spent).ok_or(InternalError::Overflow)?;
        let coinbase = self.env.coinbase;
        if !coinbase_fee.is_zero() {
            if let Some(acc) = self.db.current_accounts_state.get_mut(&coinbase) {
                acc.info.balance = state_u256_add(acc.info.balance, coinbase_fee)
                    .ok_or(InternalError::Overflow)?;
                acc.mark_modified();
            } else {
                let acc = self.db.get_account_mut(coinbase)?;
                acc.info.balance = state_u256_add(acc.info.balance, coinbase_fee)
                    .ok_or(InternalError::Overflow)?;
            }
        } else if !self.db.current_accounts_state.contains_key(&coinbase) {
            self.db.get_account(coinbase)?;
        }

        let logs = if is_success {
            std::mem::take(&mut self.substate.logs)
        } else {
            Vec::new()
        };

        Ok(ExecutionReport {
            result: tx_result,
            gas_used: gas_spent,
            gas_spent,
            gas_refunded,
            state_gas_used: 0,
            output,
            logs,
            payer_address: None,
            frame_results: None,
        })
    }
}
