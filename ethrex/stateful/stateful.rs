use std::cell::RefCell as StateRefCell;
use std::ffi::c_void;
use std::sync::atomic::{AtomicI8, Ordering};

type P = *mut c_void;
const STATE_EVMC_OSAKA: i32 = 14;
const STATE_SMALL_ADDR_LIMIT: usize = 32;
const STATE_SMALL_SLOT_LIMIT: usize = 24;
const STATE_SMALL_ORIG_LIMIT: usize = 24;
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
/// Compares `tail_be` (bytes 16..20) first so both low synthetic addresses and
/// random mainnet addresses mismatch on the first 32-bit comparison.
#[derive(Clone, Copy, Eq, Default)]
#[repr(C, align(8))]
struct FastAddr {
    lo: u64,
    hi: u64,
    tail_be: u32,
}

impl PartialEq for FastAddr {
    #[inline(always)]
    fn eq(&self, other: &Self) -> bool {
        self.tail_be == other.tail_be && self.lo == other.lo && self.hi == other.hi
    }
}

impl FastAddr {
    #[inline(always)]
    fn from_bytes(b: &[u8; 20]) -> Self {
        Self {
            lo: u64::from_ne_bytes([b[0], b[1], b[2], b[3], b[4], b[5], b[6], b[7]]),
            hi: u64::from_ne_bytes([b[8], b[9], b[10], b[11], b[12], b[13], b[14], b[15]]),
            tail_be: u32::from_be_bytes([b[16], b[17], b[18], b[19]]),
        }
    }

    #[inline(always)]
    fn to_address(self) -> Address {
        let mut out = [0u8; 20];
        let b0 = self.lo.to_ne_bytes();
        let b1 = self.hi.to_ne_bytes();
        let b2 = self.tail_be.to_be_bytes();
        out[0..8].copy_from_slice(&b0);
        out[8..16].copy_from_slice(&b1);
        out[16..20].copy_from_slice(&b2);
        Address::from(out)
    }

    #[inline(always)]
    fn is_bpo2_precompile(self) -> bool {
        (self.lo | self.hi) == 0 && (self.tail_be.wrapping_sub(1) < 17 || self.tail_be == 0x0100)
    }
}

#[inline(always)]
fn state_is_zero_32(w: &[u8; 32]) -> bool {
    let lo = u128::from_ne_bytes([
        w[0], w[1], w[2], w[3], w[4], w[5], w[6], w[7], w[8], w[9], w[10], w[11], w[12], w[13],
        w[14], w[15],
    ]);
    let hi = u128::from_ne_bytes([
        w[16], w[17], w[18], w[19], w[20], w[21], w[22], w[23], w[24], w[25], w[26], w[27], w[28],
        w[29], w[30], w[31],
    ]);
    (lo | hi) == 0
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
#[repr(C)]
struct StateCodeCacheEntry {
    lo: u64,
    hi: u64,
    tail_be: u32,
    gen_id: u32,
    ptr: *const u8,
    len: usize,
}

impl Default for StateCodeCacheEntry {
    fn default() -> Self {
        Self {
            lo: 0,
            hi: 0,
            tail_be: 0,
            gen_id: 0,
            ptr: std::ptr::null(),
            len: 0,
        }
    }
}

impl StateCodeCacheEntry {
    #[inline(always)]
    fn matches(&self, gen_id: u32, fa: FastAddr) -> bool {
        self.gen_id == gen_id
            && self.tail_be == fa.tail_be
            && self.lo == fa.lo
            && self.hi == fa.hi
    }
}

#[inline(always)]
#[expect(clippy::as_conversions, reason = "bit-masked cache index")]
fn state_code_cache_slot(fa: FastAddr) -> usize {
    ((fa.tail_be ^ (fa.tail_be >> 8)) as usize) & (STATE_CODE_CACHE_SLOTS - 1)
}

#[derive(Clone, Copy)]
struct StateRareCheckpoint {
    code_undo_len: u32,
    created_len: u32,
    selfdestruct_len: u32,
    transient_undo_len: u32,
}

struct StateScratch {
    // Hot journal vectors grouped together at the front of the struct for cache locality.
    acct_undo: Vec<StateAccountUndo>,
    slot_undo: Vec<(Address, H256, U256)>,
    warm_addrs: Vec<FastAddr>,
    warm_slots: Vec<(FastAddr, H256)>,
    dirty_bits: u8,
    // 0 = not inspected yet, 1 = initial addrs stored in warm_addrs[0..init_warm_len], 2 = check vm.substate.
    init_addrs_mode: u8,
    warm_addrs_using_set: bool,
    warm_slots_using_set: bool,
    orig_slots_using_map: bool,
    transient_using_map: bool,
    init_warm_len: u32,
    // Per-transaction direct-mapped code cache (invalidated on tx reset, CREATE deploy, or account rollback).
    code_cache_gen: u32,
    code_cache: [StateCodeCacheEntry; STATE_CODE_CACHE_SLOTS],
    // Transaction-start original storage values, lazily populated ONLY on first write of a slot.
    orig_slots: Vec<(FastAddr, H256, U256)>,
    orig_slots_map: SeededHashMap<(Address, H256), U256>,
    // Overflow hash sets (only touched if linear threshold exceeded).
    warm_addrs_set: SeededHashSet<Address>,
    warm_slots_set: SeededHashSet<(Address, H256)>,
    // Rare journals (only touched on CREATE, SELFDESTRUCT, TLOAD/TSTORE, LOG, BAL).
    code_undo: Vec<H256>,
    created_addrs: Vec<Address>,
    selfdestruct_addrs: Vec<Address>,
    transient_vec: Vec<([u8; 20], [u8; 32], [u8; 32])>,
    transient_map: SeededHashMap<([u8; 20], [u8; 32]), [u8; 32]>,
    transient_undo: Vec<([u8; 20], [u8; 32], Option<[u8; 32]>)>,
    bal_cps: Vec<BlockAccessListCheckpoint>,
    rare_cps: Vec<StateRareCheckpoint>,
}

impl Default for StateScratch {
    fn default() -> Self {
        Self {
            acct_undo: Vec::new(),
            slot_undo: Vec::new(),
            warm_addrs: Vec::new(),
            warm_slots: Vec::new(),
            dirty_bits: 0,
            init_addrs_mode: 0,
            warm_addrs_using_set: false,
            warm_slots_using_set: false,
            orig_slots_using_map: false,
            transient_using_map: false,
            init_warm_len: 0,
            code_cache_gen: 1,
            code_cache: [StateCodeCacheEntry::default(); STATE_CODE_CACHE_SLOTS],
            orig_slots: Vec::new(),
            orig_slots_map: Default::default(),
            warm_addrs_set: Default::default(),
            warm_slots_set: Default::default(),
            code_undo: Vec::new(),
            created_addrs: Vec::new(),
            selfdestruct_addrs: Vec::new(),
            transient_vec: Vec::new(),
            transient_map: Default::default(),
            transient_undo: Vec::new(),
            bal_cps: Vec::new(),
            rare_cps: Vec::new(),
        }
    }
}

impl StateScratch {
    #[inline(always)]
    fn invalidate_code_cache(&mut self) {
        let next = self.code_cache_gen.wrapping_add(1);
        if next == 0 {
            self.code_cache = [StateCodeCacheEntry::default(); STATE_CODE_CACHE_SLOTS];
            self.code_cache_gen = 1;
        } else {
            self.code_cache_gen = next;
        }
    }

    #[inline(always)]
    fn reset(&mut self) {
        let bits = self.dirty_bits;
        if bits == 0 {
            return;
        }
        self.reset_dirty(bits);
    }

    fn reset_dirty(&mut self, bits: u8) {
        self.dirty_bits = 0;
        if bits & DIRTY_ADDRS != 0 {
            self.warm_addrs.clear();
            self.init_addrs_mode = 0;
            self.init_warm_len = 0;
            if self.warm_addrs_using_set {
                self.warm_addrs_set.clear();
                self.warm_addrs_using_set = false;
            }
        }
        if bits & DIRTY_SLOTS != 0 {
            self.warm_slots.clear();
            if self.warm_slots_using_set {
                self.warm_slots_set.clear();
                self.warm_slots_using_set = false;
            }
        }
        if bits & DIRTY_WRITES != 0 {
            self.acct_undo.clear();
            self.slot_undo.clear();
            self.orig_slots.clear();
            if self.orig_slots_using_map {
                self.orig_slots_map.clear();
                self.orig_slots_using_map = false;
            }
        }
        if bits & DIRTY_CODE_CACHE != 0 {
            self.invalidate_code_cache();
        }
        if bits & DIRTY_RARE != 0 {
            self.code_undo.clear();
            self.created_addrs.clear();
            self.selfdestruct_addrs.clear();
            self.transient_vec.clear();
            if self.transient_using_map {
                self.transient_map.clear();
                self.transient_using_map = false;
            }
            self.transient_undo.clear();
            self.bal_cps.clear();
            self.rare_cps.clear();
        }
    }

    #[inline(always)]
    fn get_orig_slot(&self, fa: FastAddr, addr: Address, key: H256) -> Option<U256> {
        if self.orig_slots_using_map {
            self.get_orig_slot_map(addr, key)
        } else {
            for &(a, k, v) in &self.orig_slots {
                if a == fa && k == key {
                    return Some(v);
                }
            }
            None
        }
    }

    #[cold]
    #[inline(never)]
    fn get_orig_slot_map(&self, addr: Address, key: H256) -> Option<U256> {
        self.orig_slots_map.get(&(addr, key)).copied()
    }

    #[inline(always)]
    fn record_orig_slot(&mut self, fa: FastAddr, addr: Address, key: H256, val: U256) {
        if self.orig_slots_using_map {
            self.record_orig_slot_map(addr, key, val);
            return;
        }
        for &(a, k, _) in &self.orig_slots {
            if a == fa && k == key {
                return;
            }
        }
        self.orig_slots.push((fa, key, val));
        if self.orig_slots.len() > STATE_SMALL_ORIG_LIMIT {
            self.spill_orig_slots();
        }
    }

    #[cold]
    #[inline(never)]
    fn record_orig_slot_map(&mut self, addr: Address, key: H256, val: U256) {
        self.orig_slots_map.entry((addr, key)).or_insert(val);
    }

    #[cold]
    #[inline(never)]
    fn spill_orig_slots(&mut self) {
        self.orig_slots_map.reserve(self.orig_slots.len());
        for &(a, k, v) in &self.orig_slots {
            self.orig_slots_map.insert((a.to_address(), k), v);
        }
        self.orig_slots_using_map = true;
    }
}

thread_local! {
    static STATE_SCRATCH: StateRefCell<StateScratch> = StateRefCell::new(StateScratch::default());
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
    cur_to: Address,
    cur_to_fa: FastAddr,
    cur_is_static: bool,
    cur_depth: usize,
    has_bal: bool,
    has_precompile_moves: bool,
    has_accessed_tracker: bool,
    has_initial_slots: bool,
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
        if self.has_bal
            && let Some(recorder) = self.vm.db.bal_recorder.as_ref()
        {
            self.scratch.bal_cps.push(recorder.checkpoint());
        }
        let idx = self.scratch.rare_cps.len() as u32;
        self.scratch.rare_cps.push(StateRareCheckpoint {
            code_undo_len: self.scratch.code_undo.len() as u32,
            created_len: self.scratch.created_addrs.len() as u32,
            selfdestruct_len: self.scratch.selfdestruct_addrs.len() as u32,
            transient_undo_len: self.scratch.transient_undo.len() as u32,
        });
        idx
    }

    #[cold]
    #[inline(never)]
    fn pop_rare_checkpoint_commit(&mut self) {
        self.scratch.rare_cps.pop();
        if self.has_bal {
            self.scratch.bal_cps.pop();
        }
    }

    #[inline(never)]
    fn rollback(&mut self, cp: StateCheckpoint, pop_bal: bool) {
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
        while self.scratch.slot_undo.len() > slot_len {
            if let Some((addr, key, prev)) = self.scratch.slot_undo.pop()
                && let Some(acc) = self.vm.db.current_accounts_state.get_mut(&addr)
            {
                acc.storage.insert(key, prev);
            }
        }
        let warm_addrs_len = (cp.warm_addrs_len as usize).max(self.scratch.init_warm_len as usize);
        if self.scratch.warm_addrs.len() > warm_addrs_len {
            if self.scratch.warm_addrs_using_set {
                for a in self.scratch.warm_addrs.drain(warm_addrs_len..) {
                    self.scratch.warm_addrs_set.remove(&a.to_address());
                }
            } else {
                self.scratch.warm_addrs.truncate(warm_addrs_len);
            }
        }
        let warm_slots_len = cp.warm_slots_len as usize;
        if self.scratch.warm_slots.len() > warm_slots_len {
            if self.scratch.warm_slots_using_set {
                for (a, k) in self.scratch.warm_slots.drain(warm_slots_len..) {
                    self.scratch.warm_slots_set.remove(&(a.to_address(), k));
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
        let rare = if rare_idx != u32::MAX {
            self.scratch
                .rare_cps
                .pop()
                .unwrap_or(StateRareCheckpoint {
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
        if self.scratch.code_undo.len() > code_len {
            self.scratch.invalidate_code_cache();
            while self.scratch.code_undo.len() > code_len {
                if let Some(hash) = self.scratch.code_undo.pop() {
                    self.vm.db.evict_reverted_code(&hash);
                }
            }
        }
        self.scratch.created_addrs.truncate(rare.created_len as usize);
        self.scratch
            .selfdestruct_addrs
            .truncate(rare.selfdestruct_len as usize);
        let transient_len = rare.transient_undo_len as usize;
        while self.scratch.transient_undo.len() > transient_len {
            if let Some((a, k, prev)) = self.scratch.transient_undo.pop() {
                if self.scratch.transient_using_map {
                    match prev {
                        Some(v) => {
                            self.scratch.transient_map.insert((a, k), v);
                        }
                        None => {
                            self.scratch.transient_map.remove(&(a, k));
                        }
                    }
                } else if let Some(pos) = self
                    .scratch
                    .transient_vec
                    .iter()
                    .position(|&(ea, ek, _)| ea == a && ek == k)
                {
                    match prev {
                        Some(v) => {
                            if let Some(slot) = self.scratch.transient_vec.get_mut(pos) {
                                slot.2 = v;
                            }
                        }
                        None => {
                            self.scratch.transient_vec.swap_remove(pos);
                        }
                    }
                }
            }
        }
        if pop_bal
            && self.has_bal
            && let Some(bal_cp) = self.scratch.bal_cps.pop()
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
                    self.scratch.warm_addrs.truncate(start_len);
                    self.scratch.init_addrs_mode = 2;
                    return;
                }
                self.scratch
                    .warm_addrs
                    .extend(s.accessed_addresses.iter().map(|a| FastAddr::from_bytes(&a.0)));
            }
            cur = s.parent.as_deref();
        }
        self.scratch.init_warm_len = self.scratch.warm_addrs.len() as u32;
        self.scratch.init_addrs_mode = 1;
    }

    #[cold]
    #[inline(never)]
    fn access_account_set(&mut self, fa: FastAddr, addr: Address) -> bool {
        if !self.scratch.warm_addrs_set.insert(addr) {
            return true;
        }
        self.scratch.warm_addrs.push(fa);
        false
    }

    #[cold]
    #[inline(never)]
    fn spill_warm_addrs(&mut self) {
        self.scratch
            .warm_addrs_set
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
        for a in &self.scratch.warm_addrs {
            if *a == fa {
                return true;
            }
        }
        self.scratch.warm_addrs.push(fa);
        if self.scratch.warm_addrs.len() > STATE_SMALL_ADDR_LIMIT {
            self.spill_warm_addrs();
        }
        false
    }

    #[cold]
    #[inline(never)]
    fn access_storage_slot_slow(&mut self, fa: FastAddr, addr: Address, key: H256) -> bool {
        if self.scratch.warm_slots_set.contains(&(addr, key)) {
            return true;
        }
        if self.has_initial_slots && self.vm.substate.is_slot_accessed(&addr, &key) {
            return true;
        }
        self.scratch.warm_slots_set.insert((addr, key));
        self.scratch.warm_slots.push((fa, key));
        false
    }

    #[cold]
    #[inline(never)]
    fn spill_warm_slots(&mut self) {
        self.scratch
            .warm_slots_set
            .extend(self.scratch.warm_slots.iter().map(|&(a, k)| (a.to_address(), k)));
        self.scratch.warm_slots_using_set = true;
    }

    /// Returns `true` if `(addr, key)` was ALREADY warm, `false` if cold (and marks it warm).
    #[inline(always)]
    fn access_storage_slot(&mut self, fa: FastAddr, addr: Address, key: H256) -> bool {
        if self.scratch.warm_slots_using_set {
            return self.access_storage_slot_slow(fa, addr, key);
        }
        for &(a, k) in &self.scratch.warm_slots {
            if a == fa && k == key {
                return true;
            }
        }
        if self.has_initial_slots && self.vm.substate.is_slot_accessed(&addr, &key) {
            return true;
        }
        self.scratch.dirty_bits |= DIRTY_SLOTS;
        self.scratch.warm_slots.push((fa, key));
        if self.scratch.warm_slots.len() > STATE_SMALL_SLOT_LIMIT {
            self.spill_warm_slots();
        }
        false
    }

    #[inline(always)]
    fn is_account_created(&self, addr: &Address) -> bool {
        self.scratch.created_addrs.contains(addr) || self.vm.substate.is_account_created(addr)
    }

    #[inline(always)]
    fn add_created_account(&mut self, addr: Address) {
        if !self.is_account_created(&addr) {
            self.scratch.dirty_bits |= DIRTY_RARE;
            self.scratch.created_addrs.push(addr);
        }
    }

    #[inline(always)]
    fn add_selfdestruct(&mut self, addr: Address) -> bool {
        if self.scratch.selfdestruct_addrs.contains(&addr) || self.vm.substate.is_selfdestruct(&addr)
        {
            return true;
        }
        self.scratch.dirty_bits |= DIRTY_RARE;
        self.scratch.selfdestruct_addrs.push(addr);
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
            self.scratch.code_undo.push(code_hash);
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
        if !self.scratch.code_undo.is_empty() {
            backup
                .inserted_code_hashes
                .extend(self.scratch.code_undo.iter().copied());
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
        for &addr in &self.scratch.created_addrs {
            self.vm.substate.created_accounts.insert(addr);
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

        let prev_to = self.cur_to;
        let prev_to_fa = self.cur_to_fa;
        let prev_static = self.cur_is_static;
        self.cur_to = target;
        self.cur_to_fa = target_fa;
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

        self.cur_to = prev_to;
        self.cur_to_fa = prev_to_fa;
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
    fn resolve_code_slice(
        &mut self,
        target_fa: FastAddr,
        target: Address,
    ) -> Result<(*const u8, usize), InternalError> {
        let slot_idx = state_code_cache_slot(target_fa);
        if !self.has_accessed_tracker {
            #[expect(clippy::indexing_slicing, reason = "masked to STATE_CODE_CACHE_SLOTS")]
            let entry = self.scratch.code_cache[slot_idx];
            if entry.matches(self.scratch.code_cache_gen, target_fa) {
                return Ok((entry.ptr, entry.len));
            }
        }
        let code_hash = self.load_account_ro(target)?.info.code_hash;
        // SAFETY: `db.codes` never evicts an entry that was already present prior to a child call
        // (`evict_reverted_code` only tracks entries inserted via `Entry::Vacant`), and `Code`'s
        // underlying `Bytes` buffer lives on the heap (or static memory) and never relocates on map
        // rehash. Therefore `(ptr, len)` stays valid for the full child call lifetime.
        let (ptr, len) = if code_hash != *ethrex_common::constants::EMPTY_KECCAK_HASH {
            let code = if let Some(c) = self.vm.db.codes.get(&code_hash) {
                c
            } else {
                self.vm.db.get_code(code_hash)?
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
                    tail_be: target_fa.tail_be,
                    gen_id: self.scratch.code_cache_gen,
                    ptr,
                    len,
                };
            }
        }
        Ok((ptr, len))
    }

    #[inline(always)]
    #[expect(clippy::as_conversions, reason = "call depth is bounded by 1024")]
    fn state_child(&mut self, m: &StateMsg, r: &mut StateRet) -> Result<(), VMError> {
        let depth = self.cur_depth;
        let child_depth = depth.wrapping_add(1);
        assert_eq!(child_depth as i32, m.depth);
        if m.kind >= 3 {
            return self.state_child_create(m, r, depth, child_depth);
        }

        let target = Address::from(m.target);
        let target_fa = FastAddr::from_bytes(&m.target);
        let delegated = (m.flags & 2) != 0;
        let has_value = (m.kind == 0 || m.kind == 2) && !state_is_zero_32(&m.value);
        let should_transfer = m.kind == 0 && has_value;

        if !delegated && self.is_precompile_fast(target_fa, &target) {
            return self.state_child_precompile(m, r, target, should_transfer, has_value);
        }

        let to = Address::from(m.recipient);
        let value = if has_value {
            let sender = Address::from(m.sender);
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

        let (code_ptr, code_len) = self.resolve_code_slice(target_fa, target)?;
        if code_len == 0 {
            if should_transfer {
                let sender = Address::from(m.sender);
                self.transfer(sender, to, value)?;
                if self.vm.env.trace_eth_transfers {
                    self.vm.add_call_eth_transfer_logs(sender, to, None, value);
                }
            } else if has_value && self.vm.env.trace_eth_transfers {
                let sender = Address::from(m.sender);
                self.vm
                    .add_call_eth_transfer_logs(sender, to, Some(target), value);
            }
            r.status = 0;
            r.left = m.gas;
            r.refund = 0;
            r.data = std::ptr::null();
            r.len = 0;
            r.release = std::ptr::null_mut();
            return Ok(());
        }

        let cp = self.checkpoint();
        if should_transfer {
            let sender = Address::from(m.sender);
            self.transfer(sender, to, value)?;
            if self.vm.env.trace_eth_transfers {
                self.vm.add_call_eth_transfer_logs(sender, to, None, value);
            }
        } else if has_value && self.vm.env.trace_eth_transfers {
            let sender = Address::from(m.sender);
            self.vm
                .add_call_eth_transfer_logs(sender, to, Some(target), value);
        }

        let prev_to = self.cur_to;
        let prev_to_fa = self.cur_to_fa;
        let prev_static = self.cur_is_static;
        self.cur_to = to;
        self.cur_to_fa = FastAddr::from_bytes(&m.recipient);
        self.cur_is_static = (m.flags & 1) != 0;
        self.cur_depth = child_depth;

        let mut child_m = *m;
        child_m.kind = 0;
        child_m.flags &= 1;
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

        self.cur_to = prev_to;
        self.cur_to_fa = prev_to_fa;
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
            return Ok(());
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
        Ok(())
    }
}

// Never unwind across the C boundary. A database error invalidates this process.
#[expect(unsafe_code, reason = "FFI callback")]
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
    let address = ctx.cur_to;
    let k = H256(unsafe { *key });
    let warm = ctx.access_storage_slot(fa, address, k);
    let cur = if let Some(acc) = ctx.vm.db.current_accounts_state.get(&address) {
        if let Some(&v) = acc.storage.get(&k) {
            v
        } else if acc.status == crate::account::AccountStatus::DestroyedModified {
            U256::zero()
        } else {
            #[expect(clippy::expect_used, reason = "Never unwind across C FFI")]
            ctx.vm
                .get_storage_value(address, k)
                .expect("EVMC client database error")
        }
    } else {
        #[expect(clippy::expect_used, reason = "Never unwind across C FFI")]
        ctx.vm
            .get_storage_value(address, k)
            .expect("EVMC client database error")
    };
    let cur_be = cur.to_big_endian();
    // A cold slot cannot have an unreverted write in this transaction (any write first warmed
    // the slot, and rollback of warmth also rolled back the write), so `orig == cur` when `!warm`.
    let orig_be = if !warm || ctx.scratch.orig_slots.is_empty() {
        cur_be
    } else {
        match ctx.scratch.get_orig_slot(fa, address, k) {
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
    while ctx.scratch.slot_undo.len() > slot_undo_mark {
        if let Some((a, k, prev)) = ctx.scratch.slot_undo.pop()
            && let Some(a_mut) = ctx.vm.db.current_accounts_state.get_mut(&a)
        {
            a_mut.storage.insert(k, prev);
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

#[expect(unsafe_code, reason = "FFI callback")]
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
    let address = ctx.cur_to;
    let recs = unsafe { std::slice::from_raw_parts(records.cast::<[[u8; 32]; 3]>(), count) };
    let acct_undo_mark = ctx.scratch.acct_undo.len();
    let slot_undo_mark = ctx.scratch.slot_undo.len();
    ctx.scratch.dirty_bits |= DIRTY_WRITES;

    if ctx.has_accessed_tracker {
        #[expect(clippy::expect_used, reason = "Never unwind across C FFI")]
        let _ = ctx
            .vm
            .db
            .get_account(address)
            .expect("EVMC client database error");
    }
    let acc = match ctx.vm.db.current_accounts_state.get_mut(&address) {
        Some(a) => a,
        None => {
            #[expect(clippy::expect_used, reason = "Never unwind across C FFI")]
            let _ = ctx
                .vm
                .db
                .get_account(address)
                .expect("EVMC client database error");
            let Some(a) = ctx.vm.db.current_accounts_state.get_mut(&address) else {
                return 0;
            };
            a
        }
    };
    if acc.status == crate::account::AccountStatus::Unmodified
        || acc.status == crate::account::AccountStatus::Destroyed
        || !acc.exists
    {
        ctx.scratch.acct_undo.push(StateAccountUndo {
            addr: address,
            info: acc.info.clone(),
            status: acc.status.clone(),
            has_storage: acc.has_storage,
            exists: acc.exists,
        });
        acc.mark_modified();
    }

    for (idx, [slot, expected, next]) in recs.iter().enumerate() {
        let key = H256(*slot);
        let expected_u256 = U256::from_big_endian(expected);
        let next_u256 = U256::from_big_endian(next);

        let cur = if let Some(val_ref) = acc.storage.get_mut(&key) {
            let c = *val_ref;
            if c != expected_u256 {
                state_wb_apply_abort(ctx, acct_undo_mark, slot_undo_mark);
                return 0;
            }
            if c != next_u256 {
                *val_ref = next_u256;
            }
            c
        } else if acc.status == crate::account::AccountStatus::DestroyedModified {
            let c = U256::zero();
            if c != expected_u256 {
                state_wb_apply_abort(ctx, acct_undo_mark, slot_undo_mark);
                return 0;
            }
            acc.storage.insert(key, next_u256);
            c
        } else {
            return state_wb_apply_cold_tail(
                ctx,
                fa,
                address,
                recs.get(idx..).unwrap_or(&[]),
                acct_undo_mark,
                slot_undo_mark,
            );
        };

        if cur != next_u256 {
            ctx.scratch.slot_undo.push((address, key, cur));
            ctx.scratch.record_orig_slot(fa, address, key, cur);
        }
        if ctx.has_bal
            && let Some(recorder) = ctx.vm.db.bal_recorder.as_mut()
        {
            let slot_key = U256::from_big_endian(slot);
            if next_u256 != cur {
                recorder.capture_pre_storage(address, slot_key, cur);
                recorder.record_storage_write(address, slot_key, next_u256);
            } else {
                recorder.record_storage_read(address, slot_key);
            }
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
            ctx.scratch.slot_undo.push((address, key, cur));
            ctx.scratch.record_orig_slot(fa, address, key, cur);
        }
        if ctx.has_bal
            && let Some(recorder) = ctx.vm.db.bal_recorder.as_mut()
        {
            let slot_key = U256::from_big_endian(slot);
            if next_u256 != cur {
                recorder.capture_pre_storage(address, slot_key, cur);
                recorder.record_storage_write(address, slot_key, next_u256);
            } else {
                recorder.record_storage_read(address, slot_key);
            }
        }
    }
    1
}

#[expect(unsafe_code, reason = "FFI callback")]
unsafe extern "C" fn state_call_cb(user: P, m: *const StateMsg, r: *mut StateRet) {
    let ctx = unsafe { ctx_mut(user) };
    #[expect(clippy::expect_used, reason = "Never unwind across C FFI")]
    ctx.state_child(unsafe { &*m }, unsafe { &mut *r })
        .expect("EVMC client database error");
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
    let address = Address::from(*raw);
    #[expect(clippy::expect_used, reason = "Never unwind across C FFI")]
    let code_hash = ctx
        .load_account_ro(address)
        .expect("EVMC client database error")
        .info
        .code_hash;
    if code_hash == *ethrex_common::constants::EMPTY_KECCAK_HASH {
        if !ctx.has_accessed_tracker {
            ctx.scratch.dirty_bits |= DIRTY_CODE_CACHE;
            #[expect(clippy::indexing_slicing, reason = "masked to STATE_CODE_CACHE_SLOTS")]
            {
                ctx.scratch.code_cache[slot_idx] = StateCodeCacheEntry {
                    lo: fa.lo,
                    hi: fa.hi,
                    tail_be: fa.tail_be,
                    gen_id: ctx.scratch.code_cache_gen,
                    ptr: std::ptr::null(),
                    len: 0,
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
                    tail_be: fa.tail_be,
                    gen_id: ctx.scratch.code_cache_gen,
                    ptr: if len == 0 { std::ptr::null() } else { s.as_ptr() },
                    len,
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
    if ctx.scratch.transient_using_map {
        if let Some(&v) = ctx.scratch.transient_map.get(&(a, k)) {
            unsafe { *out = v };
            return;
        }
    } else {
        for &(ea, ek, ev) in &ctx.scratch.transient_vec {
            if ek == k && ea == a {
                unsafe { *out = ev };
                return;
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
    if ctx.scratch.transient_using_map {
        let prev = ctx.scratch.transient_map.insert((a, k), v);
        ctx.scratch.transient_undo.push((a, k, prev));
        return;
    }
    for entry in &mut ctx.scratch.transient_vec {
        if entry.1 == k && entry.0 == a {
            let prev = entry.2;
            entry.2 = v;
            ctx.scratch.transient_undo.push((a, k, Some(prev)));
            return;
        }
    }
    ctx.scratch.transient_undo.push((a, k, None));
    ctx.scratch.transient_vec.push((a, k, v));
    if ctx.scratch.transient_vec.len() > STATE_SMALL_TRANSIENT_LIMIT {
        ctx.scratch
            .transient_map
            .reserve(ctx.scratch.transient_vec.len());
        for &(ea, ek, ev) in &ctx.scratch.transient_vec {
            ctx.scratch.transient_map.insert((ea, ek), ev);
        }
        ctx.scratch.transient_vec.clear();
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
                cur_to: to,
                cur_to_fa: FastAddr::from_bytes(&to.0),
                cur_is_static: is_static,
                cur_depth: depth,
                has_bal,
                has_precompile_moves,
                has_accessed_tracker,
                has_initial_slots,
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
                    if !ctx.scratch.selfdestruct_addrs.is_empty() {
                        for &addr in &ctx.scratch.selfdestruct_addrs {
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
                if !ctx.scratch.selfdestruct_addrs.is_empty() {
                    for &addr in &ctx.scratch.selfdestruct_addrs {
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
