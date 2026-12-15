// Zero-dependency Rust FFI parity, rollback, nested call, Tier 2 lifecycle, and
// cross-thread LIFO pool harness matching ethrex/stateful/stateful.rs exact #[repr(C)]
// layouts against c-stateful/bridge.o and real libguillotine_evmc.{so,dylib}.
use std::collections::HashMap;
use std::ffi::c_void;
use std::sync::atomic::{AtomicI8, Ordering};

type P = *mut c_void;
const STATE_EVMC_OSAKA: i32 = 14;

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
    hashes: *const [u8; 32],
    count: usize,
    initcodes: P,
    initcount: usize,
}

#[repr(C)]
struct StateVtable {
    wb_load: unsafe extern "C" fn(P, *const [u8; 20], *const [u8; 32], *mut [u8; 32], *mut [u8; 32]) -> i32,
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
    set_storage: Option<unsafe extern "C" fn(P, *const [u8; 20], *const [u8; 32], *const [u8; 32]) -> i32>,
    access_storage: Option<unsafe extern "C" fn(P, *const [u8; 20], *const [u8; 32]) -> i32>,
}

const _: () = assert!(
    size_of::<StateMsg>() == 184
        && size_of::<StateRet>() == 72
        && size_of::<StateTx>() == 256
        && size_of::<StateVtable>() == 18 * size_of::<usize>()
);

unsafe extern "C" {
    fn state_mode() -> i32;
    fn state_run_v2(user: P, vt: *const StateVtable, rev: i32, m: *mut StateMsg, r: *mut StateRet);
    fn state_free(r: *mut StateRet);
    fn state_output(r: *mut StateRet, data: *const u8, n: usize);
}

static STATE_MODE_CACHE: AtomicI8 = AtomicI8::new(-1);

fn state_mode_fast() -> bool {
    let cached = STATE_MODE_CACHE.load(Ordering::Acquire);
    if cached >= 0 {
        return cached != 0;
    }
    let m = unsafe { state_mode() };
    STATE_MODE_CACHE.store(if m != 0 { 1 } else { 0 }, Ordering::Release);
    m != 0
}

#[derive(Clone, Default)]
struct World {
    storage: HashMap<([u8; 20], [u8; 32]), ([u8; 32], [u8; 32], bool)>,
    transient: HashMap<([u8; 20], [u8; 32]), [u8; 32]>,
    logs: Vec<([u8; 20], Vec<[u8; 32]>, Vec<u8>)>,
}

struct MockVm {
    block_number: i64,
    recipient: [u8; 20],
    blob_hashes: Vec<[u8; 32]>,
    codes: HashMap<[u8; 20], Vec<u8>>,
    world: World,
    snaps: Vec<World>,
    tx_calls: usize,
    wb_loads: usize,
    wb_applies: usize,
    wb_records: usize,
    child_calls: usize,
    inline_outs: usize,
    heap_outs: usize,
}

impl MockVm {
    fn new(block_number: i64) -> Self {
        let mut blob = [0u8; 32];
        blob[31] = (block_number & 0xff) as u8;
        Self {
            block_number,
            recipient: [0u8; 20],
            blob_hashes: vec![blob],
            codes: HashMap::new(),
            world: World::default(),
            snaps: Vec::new(),
            tx_calls: 0,
            wb_loads: 0,
            wb_applies: 0,
            wb_records: 0,
            child_calls: 0,
            inline_outs: 0,
            heap_outs: 0,
        }
    }

    fn run_frame(&mut self, msg: &mut StateMsg) -> (i32, i64, i64, Vec<u8>) {
        let prev = self.recipient;
        self.recipient = msg.recipient;
        self.snaps.push(self.world.clone());
        let mut ret = StateRet::default();
        unsafe {
            state_run_v2(
                std::ptr::from_mut(self).cast(),
                &VTABLE,
                STATE_EVMC_OSAKA,
                msg,
                &mut ret,
            );
        }
        let out = if ret.len == 0 {
            Vec::new()
        } else {
            unsafe { std::slice::from_raw_parts(ret.data, ret.len) }.to_vec()
        };
        if !ret.release.is_null() {
            unsafe { state_free(&mut ret) };
        }
        if ret.status == 0 {
            self.snaps.pop();
        } else {
            self.world = self.snaps.pop().unwrap();
        }
        self.recipient = prev;
        (ret.status, ret.left, ret.refund, out)
    }

    fn slot_byte(&self, addr_id: u8, key_id: u8) -> u8 {
        let mut a = [0u8; 20];
        let mut k = [0u8; 32];
        a[19] = addr_id;
        k[31] = key_id;
        self.world.storage.get(&(a, k)).map(|e| e.1[31]).unwrap_or(0)
    }
}

unsafe extern "C" fn cb_wb_load(
    user: P,
    addr: *const [u8; 20],
    key: *const [u8; 32],
    orig: *mut [u8; 32],
    cur: *mut [u8; 32],
) -> i32 {
    let vm = unsafe { &mut *user.cast::<MockVm>() };
    let a = unsafe { *addr };
    let k = unsafe { *key };
    if a != vm.recipient {
        return -1;
    }
    let entry = vm.world.storage.entry((a, k)).or_insert(([0; 32], [0; 32], false));
    let warm = entry.2;
    entry.2 = true;
    unsafe {
        *orig = entry.0;
        *cur = entry.1;
    }
    vm.wb_loads += 1;
    i32::from(warm)
}

unsafe extern "C" fn cb_wb_apply(user: P, addr: *const [u8; 20], recs: *const u8, count: usize) -> i32 {
    let vm = unsafe { &mut *user.cast::<MockVm>() };
    let a = unsafe { *addr };
    if a != vm.recipient || !(1..=64).contains(&count) {
        return 0;
    }
    let slice = unsafe { std::slice::from_raw_parts(recs.cast::<[[u8; 32]; 3]>(), count) };
    for [slot, expected, next] in slice {
        let entry = vm.world.storage.entry((a, *slot)).or_insert(([0; 32], [0; 32], true));
        if entry.1 != *expected {
            return 0;
        }
        entry.1 = *next;
    }
    vm.wb_applies += 1;
    vm.wb_records += count;
    1
}

unsafe extern "C" fn cb_call(user: P, cm: *const StateMsg, cr: *mut StateRet) {
    let vm = unsafe { &mut *user.cast::<MockVm>() };
    let m = unsafe { &*cm };
    let r = unsafe { &mut *cr };
    vm.child_calls += 1;
    let code = vm.codes.get(&m.target).cloned().unwrap_or_default();
    let input = if m.len == 0 {
        Vec::new()
    } else {
        unsafe { std::slice::from_raw_parts(m.input, m.len) }.to_vec()
    };
    let mut child = StateMsg {
        kind: m.kind,
        flags: m.flags,
        depth: m.depth,
        gas: m.gas,
        recipient: m.recipient,
        sender: m.sender,
        input: if input.is_empty() { std::ptr::null() } else { input.as_ptr() },
        len: input.len(),
        value: m.value,
        salt: m.salt,
        target: m.target,
        code: if code.is_empty() { std::ptr::null() } else { code.as_ptr() },
        size: code.len(),
    };
    let (status, left, refund, out) = vm.run_frame(&mut child);
    r.status = status;
    r.left = left;
    r.refund = if status == 0 { refund } else { 0 };
    if !out.is_empty() {
        unsafe { state_output(r, out.as_ptr(), out.len()) };
        if r.release.is_null() {
            vm.inline_outs += 1;
        } else {
            vm.heap_outs += 1;
        }
    }
}

unsafe extern "C" fn cb_tx(user: P, out: *mut StateTx) {
    let vm = unsafe { &mut *user.cast::<MockVm>() };
    vm.tx_calls += 1;
    let t = unsafe { &mut *out };
    t.price = [0; 32];
    t.origin = [0; 20];
    t.origin[19] = 0x11;
    t.miner = [0; 20];
    t.miner[19] = 0x22;
    t.number = vm.block_number;
    t.timestamp = 1700000000;
    t.limit = 30000000;
    t.randao = [0; 32];
    t.chain = [0; 32];
    t.chain[31] = 1;
    t.base = [0; 32];
    t.blob = [0; 32];
    t.hashes = vm.blob_hashes.as_ptr();
    t.count = vm.blob_hashes.len();
    t.initcodes = std::ptr::null_mut();
    t.initcount = 0;
}

unsafe extern "C" fn cb_access_account(_u: P, _a: *const [u8; 20]) -> i32 { 1 }
unsafe extern "C" fn cb_exists(u: P, a: *const [u8; 20]) -> i32 {
    let vm = unsafe { &*u.cast::<MockVm>() };
    i32::from(vm.codes.contains_key(unsafe { &*a }))
}
unsafe extern "C" fn cb_balance(_u: P, a: *const [u8; 20], o: *mut [u8; 32]) {
    let mut w = [0u8; 32];
    w[31] = unsafe { (*a)[19] };
    unsafe { *o = w };
}
unsafe extern "C" fn cb_code_size(u: P, a: *const [u8; 20]) -> usize {
    let vm = unsafe { &*u.cast::<MockVm>() };
    vm.codes.get(unsafe { &*a }).map(|c| c.len()).unwrap_or(0)
}
unsafe extern "C" fn cb_code_hash(_u: P, a: *const [u8; 20], o: *mut [u8; 32]) {
    let mut w = [0u8; 32];
    w[31] = unsafe { (*a)[19] ^ 0xA5 };
    unsafe { *o = w };
}
unsafe extern "C" fn cb_copy_code(u: P, a: *const [u8; 20], off: usize, buf: *mut u8, sz: usize) -> usize {
    let vm = unsafe { &*u.cast::<MockVm>() };
    let Some(code) = vm.codes.get(unsafe { &*a }) else { return 0 };
    let n = code.len().saturating_sub(off).min(sz);
    if n > 0 {
        unsafe { std::ptr::copy_nonoverlapping(code.as_ptr().add(off), buf, n) };
    }
    n
}
unsafe extern "C" fn cb_destruct(_u: P, _a: *const [u8; 20], _b: *const [u8; 20]) -> i32 { 1 }
unsafe extern "C" fn cb_block_hash(_u: P, n: i64, o: *mut [u8; 32]) {
    let mut w = [0u8; 32];
    w[31] = (n & 0xff) as u8;
    unsafe { *o = w };
}
unsafe extern "C" fn cb_emit_log(
    u: P,
    a: *const [u8; 20],
    d: *const u8,
    dl: usize,
    t: *const u8,
    tc: usize,
) {
    let vm = unsafe { &mut *u.cast::<MockVm>() };
    let topics = if tc == 0 {
        Vec::new()
    } else {
        unsafe { std::slice::from_raw_parts(t.cast::<[u8; 32]>(), tc) }.to_vec()
    };
    let data = if dl == 0 {
        Vec::new()
    } else {
        unsafe { std::slice::from_raw_parts(d, dl) }.to_vec()
    };
    vm.world.logs.push((unsafe { *a }, topics, data));
}
unsafe extern "C" fn cb_tget(u: P, a: *const [u8; 20], k: *const [u8; 32], o: *mut [u8; 32]) {
    let vm = unsafe { &*u.cast::<MockVm>() };
    let v = vm.world.transient.get(&(unsafe { *a }, unsafe { *k })).copied().unwrap_or([0; 32]);
    unsafe { *o = v };
}
unsafe extern "C" fn cb_tset(u: P, a: *const [u8; 20], k: *const [u8; 32], v: *const [u8; 32]) {
    let vm = unsafe { &mut *u.cast::<MockVm>() };
    vm.world.transient.insert((unsafe { *a }, unsafe { *k }), unsafe { *v });
}

static VTABLE: StateVtable = StateVtable {
    wb_load: cb_wb_load,
    wb_apply: cb_wb_apply,
    call: cb_call,
    tx_context: cb_tx,
    access_account: cb_access_account,
    account_exists: cb_exists,
    get_balance: cb_balance,
    get_code_size: cb_code_size,
    get_code_hash: cb_code_hash,
    copy_code: cb_copy_code,
    selfdestruct: cb_destruct,
    get_block_hash: cb_block_hash,
    emit_log: cb_emit_log,
    get_transient: cb_tget,
    set_transient: cb_tset,
    get_storage: None,
    set_storage: None,
    access_storage: None,
};

fn p1(c: &mut Vec<u8>, v: u8) { c.push(0x60); c.push(v); }
fn p2(c: &mut Vec<u8>, v: u16) { c.push(0x61); c.push((v >> 8) as u8); c.push((v & 0xff) as u8); }

fn make_top_msg(addr_id: u8, code: &[u8], input: &[u8], gas: i64) -> StateMsg {
    let mut rec = [0u8; 20];
    rec[19] = addr_id;
    let mut snd = [0u8; 20];
    snd[19] = 0x11;
    StateMsg {
        kind: 0,
        flags: 0,
        depth: 0,
        gas,
        recipient: rec,
        sender: snd,
        input: if input.is_empty() { std::ptr::null() } else { input.as_ptr() },
        len: input.len(),
        value: [0; 32],
        salt: [0; 32],
        target: rec,
        code: code.as_ptr(),
        size: code.len(),
    }
}

fn make_tier2_code() -> Vec<u8> {
    let mut c = Vec::new();
    p1(&mut c, 0);
    p2(&mut c, 30000);
    let lp = c.len() as u16;
    c.extend_from_slice(&[0x5b, 0x90, 0x60, 1, 0x01, 0x90, 0x60, 1, 0x90, 0x03, 0x80]);
    p2(&mut c, lp);
    c.extend_from_slice(&[0x57, 0x50]);
    for _ in 0..180 {
        c.extend_from_slice(&[0x60, 1, 0x01]);
    }
    c.extend_from_slice(&[0x43, 0x01, 0x60, 0, 0x52, 0x60, 32, 0x60, 0, 0xf3]);
    assert!(c.len() >= 520);
    c
}

fn main() {
    assert!(state_mode_fast());

    // 1. Storage write-back + restore-to-initial + 70-slot multi-batch + REVERT rollback
    {
        let mut c = Vec::new();
        p1(&mut c, 0x11); p1(&mut c, 0); c.push(0x55);
        p1(&mut c, 0x22); p1(&mut c, 1); c.push(0x55);
        p1(&mut c, 0x33); p1(&mut c, 2); c.push(0x55);
        p1(&mut c, 0x00); p1(&mut c, 2); c.push(0x55); // restore to 0
        p1(&mut c, 0); c.push(0x54);
        p1(&mut c, 1); c.push(0x54);
        c.push(0x01);
        p1(&mut c, 0); c.push(0x52);
        p1(&mut c, 32); p1(&mut c, 0); c.push(0xf3);
        let mut vm = MockVm::new(100);
        let mut rec = [0u8; 20]; rec[19] = 0x55;
        vm.codes.insert(rec, c.clone());
        let mut m = make_top_msg(0x55, &c, &[], 500_000);
        let (st, _left, _ref, out) = vm.run_frame(&mut m);
        assert_eq!(st, 0);
        assert_eq!(out.len(), 32);
        assert_eq!(out[31], 0x33);
        assert_eq!(vm.wb_loads, 3);
        assert_eq!(vm.wb_applies, 1);
        assert_eq!(vm.wb_records, 2);
        assert_eq!(vm.slot_byte(0x55, 0), 0x11);
        assert_eq!(vm.slot_byte(0x55, 1), 0x22);
        assert_eq!(vm.slot_byte(0x55, 2), 0x00);
    }

    // 1b. REVERT discards dirty write-back slots without calling wb_apply
    {
        let mut c = Vec::new();
        p1(&mut c, 0x77); p1(&mut c, 5); c.push(0x55);
        p1(&mut c, 0xAB); p1(&mut c, 0); c.push(0x52);
        p1(&mut c, 32); p1(&mut c, 0); c.push(0xfd); // REVERT(0, 32)
        let mut vm = MockVm::new(101);
        let mut m = make_top_msg(0x55, &c, &[], 500_000);
        let (st, _left, _ref, out) = vm.run_frame(&mut m);
        assert_eq!(st, 2); // EVMC_REVERT
        assert_eq!(out.len(), 32);
        assert_eq!(out[31], 0xAB);
        assert_eq!(vm.wb_applies, 0);
        assert_eq!(vm.slot_byte(0x55, 5), 0);
    }

    // 1c. 70-slot loop forces spill past 4-slot inline write-back + 2 apply batches (64 + 6)
    {
        let mut c = Vec::new();
        p1(&mut c, 0);
        let jd = c.len() as u16;
        c.extend_from_slice(&[0x5b, 0x80, 0x60, 70, 0x11, 0x15]);
        let px = c.len() + 1;
        p2(&mut c, 0);
        c.extend_from_slice(&[0x57, 0x80, 0x60, 1, 0x01, 0x81, 0x55, 0x60, 1, 0x01]);
        p2(&mut c, jd);
        c.push(0x56);
        let ex = c.len() as u16;
        c.extend_from_slice(&[0x5b, 0x50, 0x00]);
        c[px] = (ex >> 8) as u8;
        c[px + 1] = (ex & 0xff) as u8;
        let mut vm = MockVm::new(102);
        let mut m = make_top_msg(0x55, &c, &[], 5_000_000);
        let (st, _left, _ref, _out) = vm.run_frame(&mut m);
        assert_eq!(st, 0);
        assert_eq!(vm.wb_loads, 70);
        assert_eq!(vm.wb_applies, 2);
        assert_eq!(vm.wb_records, 70);
        for i in 0..70u8 {
            assert_eq!(vm.slot_byte(0x55, i), i + 1);
        }
    }

    // 2. Recursive nested calls (depth 8) + inline (<=512B) & heap (>512B) outputs + Tx caching
    {
        let mut c = Vec::new();
        c.extend_from_slice(&[0x43, 0x60, 0, 0x52, 0x60, 0, 0x35, 0x60, 248, 0x1c, 0x80, 0x15]);
        let p_leaf = c.len() + 1;
        p2(&mut c, 0); c.push(0x57);
        c.extend_from_slice(&[0x60, 1, 0x90, 0x03, 0x60, 0, 0x53]);
        c.extend_from_slice(&[0x60, 2, 0x60, 1, 0x60, 1, 0x37]);
        c.extend_from_slice(&[0x60, 0, 0x60, 0, 0x60, 3, 0x60, 0, 0x60, 0, 0x60, 0x55]);
        p2(&mut c, 0xFFFF);
        c.extend_from_slice(&[0xf1, 0x50, 0x3d, 0x60, 0, 0x60, 0, 0x3e, 0x3d, 0x60, 0, 0xf3]);
        let pc_leaf = c.len() as u16;
        c.extend_from_slice(&[0x5b, 0x50, 0x60, 1, 0x35, 0x60, 240, 0x1c, 0x60, 0, 0xf3]);
        c[p_leaf] = (pc_leaf >> 8) as u8;
        c[p_leaf + 1] = (pc_leaf & 0xff) as u8;

        for sz in [32usize, 512, 513, 1024] {
            let mut vm = MockVm::new(300 + sz as i64);
            let mut rec = [0u8; 20]; rec[19] = 0x55;
            vm.codes.insert(rec, c.clone());
            let inp = [8u8, (sz >> 8) as u8, (sz & 0xff) as u8];
            let mut m = make_top_msg(0x55, &c, &inp, 10_000_000);
            let (st, _left, _ref, out) = vm.run_frame(&mut m);
            assert_eq!(st, 0);
            assert_eq!(out.len(), sz);
            assert_eq!(vm.child_calls, 8);
            assert_eq!(vm.tx_calls, 1); // cached across all 9 levels!
            if sz <= 512 {
                assert_eq!((vm.inline_outs, vm.heap_outs), (8, 0));
            } else {
                assert_eq!((vm.inline_outs, vm.heap_outs), (0, 8));
            }
        }
    }

    // 3. Tier 2 JIT compilation + cross-thread sequential LIFO reuse across Rust std::thread
    {
        let t2 = make_tier2_code();
        for i in 0..5 {
            let mut vm = MockVm::new(1000 + i);
            let mut m = make_top_msg(0x55, &t2, &[], 2_000_000);
            let (st, _l, _rf, out) = vm.run_frame(&mut m);
            assert_eq!(st, 0);
            let got = ((out[30] as u64) << 8) | (out[31] as u64);
            assert_eq!(got, 30180 + (1000 + i) as u64);
        }
        for i in 0..4 {
            let code_clone = t2.clone();
            std::thread::spawn(move || {
                let mut vm = MockVm::new(2000 + i);
                let mut m = make_top_msg(0x55, &code_clone, &[], 2_000_000);
                let (st, _l, _rf, out) = vm.run_frame(&mut m);
                assert_eq!(st, 0);
                let got = ((out[30] as u64) << 8) | (out[31] as u64);
                assert_eq!(got, 30180 + (2000 + i) as u64);
            })
            .join()
            .unwrap();
        }
    }

    println!("PASS ethrex-stateful-ffi-harness (Rust -> c-stateful -> real libguillotine_evmc)");
}
