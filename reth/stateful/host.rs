use alloy_primitives::{Address, B256, Bytes, U256};
use evm2::{
    BaseEvmTypes, Evm, ExecutionConfig, ExecutionError, SpecId,
    bytecode::Bytecode,
    evm::InterpreterRunner,
    interpreter::{Host, InstrStop, Interpreter, Message, MessageKind, derive_create_destination},
};
use std::{
    borrow::Cow,
    fs::{File, OpenOptions},
    io::Write,
    ptr,
    sync::LazyLock,
};

#[derive(Debug)]
pub(super) struct Guillotine {
    pub(super) stock: bool,
}

// EVMC v12. Only a synchronous execute may use the pointers in Message12 and Tx.
#[repr(C)]
struct Message12 {
    kind: i32,
    flags: u32,
    depth: i32,
    gas: i64,
    recipient: Address,
    sender: Address,
    input: *const u8,
    len: usize,
    value: B256,
    salt: B256,
    code_address: Address,
    code: *const u8,
    size: usize,
}
#[repr(C)]
struct Tx {
    price: B256,
    origin: Address,
    coinbase: Address,
    number: i64,
    timestamp: i64,
    limit: i64,
    randao: B256,
    chain: B256,
    base: B256,
    blob_fee: B256,
    hashes: *const B256,
    count: usize,
    initcodes: *const B256,
    initcount: usize,
}
#[repr(C)]
struct Result12 {
    status: i32,
    left: i64,
    refund: i64,
    output: *const u8,
    size: usize,
    release: Option<unsafe extern "C" fn(*const Result12)>,
    address: Address,
    padding: [u8; 4],
}
const _: () = {
    assert!(std::mem::size_of::<Message12>() == 184);
    assert!(std::mem::size_of::<Tx>() == 256);
    assert!(std::mem::size_of::<Result12>() == 72);
};

impl Result12 {
    fn error() -> Self {
        Self {
            status: -1,
            left: 0,
            refund: 0,
            output: ptr::null(),
            size: 0,
            release: None,
            address: Address::ZERO,
            padding: [0; 4],
        }
    }
}
// The context is a borrowed, opaque handle. Child calls reborrow the same Evm
// synchronously. Never retain a host pointer or an evm2 interpreter reference.
struct Ctx<'a, 'b> {
    host: &'a mut Evm<'b, BaseEvmTypes>,
    error: Option<ExecutionError>,
    hashes: Vec<B256>,
    depth: u16,
    caller: Address,
    value: U256,
    destroyed: bool,
    wb_static: bool,
    authority: Option<Address>,
    // One owned load per frame. Consume it before any call or creation
    // can change code or revert account warmth in a nested checkpoint.
    sized: Option<(Address, Bytecode)>,
}
impl Ctx<'_, '_> {
    fn fail(&mut self, e: impl std::fmt::Display) {
        self.error
            .get_or_insert_with(|| ExecutionError::Fatal(e.to_string().into()));
    }
}
macro_rules! checked {
    ($c:expr,$op:expr,$default:expr) => {
        match $op {
            Ok(v) => v,
            Err(e) => {
                $c.fail(e);
                return $default;
            }
        }
    };
}
type A = Address;
type B = B256;
#[repr(C)]
struct Interface {
    exists: extern "C" fn(&mut Ctx<'_, '_>, &A) -> bool,
    get: extern "C" fn(&mut Ctx<'_, '_>, &A, &B) -> B,
    set: extern "C" fn(&mut Ctx<'_, '_>, &A, &B, &B) -> i32,
    balance: extern "C" fn(&mut Ctx<'_, '_>, &A) -> B,
    size: extern "C" fn(&mut Ctx<'_, '_>, &A) -> usize,
    hash: extern "C" fn(&mut Ctx<'_, '_>, &A) -> B,
    copy: extern "C" fn(&mut Ctx<'_, '_>, &A, usize, *mut u8, usize) -> usize,
    destroy: extern "C" fn(&mut Ctx<'_, '_>, &A, &A) -> bool,
    call: extern "C" fn(&mut Ctx<'_, '_>, &Message12) -> Result12,
    tx: extern "C" fn(&mut Ctx<'_, '_>) -> Tx,
    block: extern "C" fn(&mut Ctx<'_, '_>, i64) -> B,
    log: extern "C" fn(&mut Ctx<'_, '_>, &A, *const u8, usize, *const B, usize),
    access: extern "C" fn(&mut Ctx<'_, '_>, &A) -> i32,
    slot: extern "C" fn(&mut Ctx<'_, '_>, &A, &B) -> i32,
    tget: extern "C" fn(&mut Ctx<'_, '_>, &A, &B) -> B,
    tset: extern "C" fn(&mut Ctx<'_, '_>, &A, &B, &B),
}
static HOST: Interface = Interface {
    exists,
    get,
    set,
    balance,
    size,
    hash,
    copy,
    destroy,
    call,
    tx,
    block,
    log,
    access,
    slot,
    tget,
    tset,
};
unsafe extern "C" {
    fn reth_wb_enabled() -> i32;
    fn reth_keccak_state() -> i32;
    fn reth_stack_size() -> usize;
    fn reth_execute(
        host: &Interface,
        context: *mut std::ffi::c_void,
        revision: i32,
        msg: &Message12,
    ) -> Result12;
}
fn word(v: &B) -> U256 {
    U256::from_be_bytes(v.0)
}
fn bytes(v: U256) -> B {
    B256::from(v.to_be_bytes::<32>())
}
extern "C" fn exists(c: &mut Ctx<'_, '_>, a: &A) -> bool {
    checked!(c, c.host.read_account_info(a), false).is_some_and(|i| !i.is_empty())
}
extern "C" fn balance(c: &mut Ctx<'_, '_>, a: &A) -> B {
    checked!(c, c.host.read_account_info(a), B::ZERO).map_or(B::ZERO, |i| bytes(i.balance))
}
extern "C" fn hash(c: &mut Ctx<'_, '_>, a: &A) -> B {
    checked!(c, c.host.read_account_info(a), B::ZERO)
        .filter(|i| !i.is_empty())
        .map_or(B::ZERO, |i| i.code_hash)
}
extern "C" fn size(c: &mut Ctx<'_, '_>, a: &A) -> usize {
    let code = checked!(c, c.host.load_account(a, true, false), 0).code;
    let len = code.original_byte_slice().len();
    c.sized = Some((*a, code));
    len
}
extern "C" fn copy(c: &mut Ctx<'_, '_>, a: &A, offset: usize, out: *mut u8, len: usize) -> usize {
    let code = match c.sized.take() {
        Some((addr, code)) if addr == *a => code,
        _ => checked!(c, c.host.load_account(a, true, false), 0).code,
    };
    let data = code.original_byte_slice().get(offset..).unwrap_or_default();
    if offset == 0 && len == 23 && code.is_eip7702() {
        c.authority = Some(*a);
    }
    let n = data.len().min(len);
    if n != 0 {
        unsafe { ptr::copy_nonoverlapping(data.as_ptr(), out, n) }
    }
    n
}
extern "C" fn access(c: &mut Ctx<'_, '_>, a: &A) -> i32 {
    (!checked!(c, c.host.load_account(a, false, false), 0).is_cold) as i32
}
extern "C" fn slot(c: &mut Ctx<'_, '_>, a: &A, k: &B) -> i32 {
    if unsafe { reth_wb_enabled() } != 0 {
        c.fail("legacy storage callback in write-back profile");
        return 0;
    }
    (!checked!(c, c.host.sload(a, &word(k), false), 0).is_cold) as i32
}
extern "C" fn get(c: &mut Ctx<'_, '_>, a: &A, k: &B) -> B {
    if unsafe { reth_wb_enabled() } != 0 {
        c.fail("legacy storage callback in write-back profile");
        return B::ZERO;
    }
    bytes(checked!(c, c.host.sload(a, &word(k), false), B::ZERO).value)
}
extern "C" fn set(c: &mut Ctx<'_, '_>, a: &A, k: &B, v: &B) -> i32 {
    if unsafe { reth_wb_enabled() } != 0 {
        c.fail("legacy storage callback in write-back profile");
        return 0;
    }
    callback(0);
    let change = checked!(c, c.host.sstore(a, &word(k), &word(v), false), 0);
    let (o, p, n) = (
        change.original_value,
        change.present_value,
        change.new_value,
    );
    if p == n {
        0
    } else if o == p {
        if o.is_zero() {
            1
        } else if n.is_zero() {
            2
        } else {
            3
        }
    } else if p.is_zero() {
        if n == o { 6 } else { 4 }
    } else if n.is_zero() {
        if o.is_zero() { 7 } else { 5 }
    } else if n == o {
        8
    } else {
        0
    }
}
extern "C" fn tget(c: &mut Ctx<'_, '_>, a: &A, k: &B) -> B {
    bytes(c.host.tload(a, &word(k)))
}
extern "C" fn tset(c: &mut Ctx<'_, '_>, a: &A, k: &B, v: &B) {
    callback(1);
    c.host.tstore(a, &word(k), &word(v))
}
extern "C" fn block(c: &mut Ctx<'_, '_>, num: i64) -> B {
    checked!(c, c.host.block_hash(&U256::from(num as u64)), B::ZERO)
}
extern "C" fn destroy(c: &mut Ctx<'_, '_>, a: &A, b: &A) -> bool {
    c.sized = None;
    let result = checked!(c, c.host.selfdestruct(a, b, false), false);
    c.destroyed = true;
    !result.previously_destroyed
}
unsafe fn borrowed<'a, T>(p: *const T, n: usize) -> &'a [T] {
    if n == 0 {
        &[]
    } else {
        unsafe { std::slice::from_raw_parts(p, n) }
    }
}
extern "C" fn log(c: &mut Ctx<'_, '_>, a: &A, p: *const u8, n: usize, t: *const B, m: usize) {
    callback(2);
    unsafe {
        Host::log(
            c.host,
            a,
            Cow::Borrowed(borrowed(t, m)),
            Cow::Borrowed(borrowed(p, n)),
        )
    }
}
extern "C" fn tx(c: &mut Ctx<'_, '_>) -> Tx {
    let t = c.host.tx_env();
    let (price, origin, chain) = (bytes(t.gas_price), t.origin, bytes(t.chain_id));
    // EVMC may request the context repeatedly. The returned pointer stays
    // valid until this frame returns, including across nested host calls.
    if c.hashes.is_empty() {
        c.hashes.extend(t.blob_hashes.iter().copied().map(bytes));
    }
    let b = c.host.block_env();
    let mut overflow = false;
    let mut number = |w: U256| {
        i64::try_from(w).unwrap_or_else(|_| {
            overflow = true;
            0
        })
    };
    let result = Tx {
        price,
        origin,
        chain,
        coinbase: b.beneficiary,
        number: number(b.number),
        timestamp: number(b.timestamp),
        limit: number(b.gas_limit),
        randao: bytes(b.prevrandao),
        base: bytes(b.basefee),
        blob_fee: bytes(b.blob_basefee),
        hashes: c.hashes.as_ptr(),
        count: c.hashes.len(),
        initcodes: ptr::null(),
        initcount: 0,
    };
    if overflow {
        c.fail("EVMC block field out of range");
    }
    result
}
unsafe extern "C" fn release(p: *const Result12) {
    // Only results created in call() use this release function.
    unsafe {
        let r = &*p;
        drop(Box::from_raw(ptr::slice_from_raw_parts_mut(
            r.output.cast_mut(),
            r.size,
        )))
    }
}
extern "C" fn call(c: &mut Ctx<'_, '_>, m: &Message12) -> Result12 {
    callback(if m.kind == 3 || m.kind == 4 { 4 } else { 3 });
    if m.flags & 2 != 0 {
        callback(5);
    }
    if m.gas < 0 || m.depth != i32::from(c.depth) + 1 {
        c.fail("invalid EVMC child");
        return Result12::error();
    }
    let input = Bytes::copy_from_slice(unsafe { borrowed(m.input, m.len) });
    let sized = c.sized.take();
    let mut child = Message::<BaseEvmTypes>::default();
    child.depth = m.depth as u16;
    child.gas_limit = m.gas as u64;
    child.kind = match m.kind {
        0 if m.flags & 1 != 0 => MessageKind::StaticCall,
        0 => MessageKind::Call,
        1 => MessageKind::DelegateCall,
        2 => MessageKind::CallCode,
        3 => MessageKind::Create,
        4 => MessageKind::Create2,
        _ => {
            c.fail("unknown EVMC kind");
            return Result12::error();
        }
    };
    child.caller_is_static = m.flags & 1 != 0;
    child.caller = if m.kind == 1 { c.caller } else { m.sender };
    child.value = if m.kind == 1 { c.value } else { word(&m.value) };
    child.salt = m.salt;
    if child.kind.is_create() {
        let nonce = checked!(
            c,
            c.host.read_account_info(&child.caller),
            Result12::error()
        )
        .map_or(0, |a| a.nonce);
        child.destination =
            derive_create_destination(child.kind, &child.caller, &child.salt, &input, nonce);
        child.call_target = child.destination;
        child.code_address = child.destination;
        child.code = Bytecode::new_legacy(input.clone());
    } else {
        child.destination = m.recipient;
        // The engine resolves a delegation once. Preserve the original target
        // for native precompile selection and the resolved address for bytecode.
        child.call_target = if m.flags & 2 != 0 {
            let Some(authority) = c.authority.take() else {
                c.fail("missing EIP-7702 authority");
                return Result12::error();
            };
            authority
        } else {
            m.code_address
        };
        child.code_address = m.code_address;
        child.code = match sized {
            Some((addr, code)) if addr == child.code_address => code,
            _ => {
                checked!(
                    c,
                    c.host.load_account(&child.code_address, true, false),
                    Result12::error()
                )
                .code
            }
        };
    }
    child.input = input.into();
    let r = checked!(c, c.host.execute_message(&mut child), Result12::error());
    let mut out = Result12::error();
    out.status = match r.stop {
        s if s.is_success() => 0,
        InstrStop::Revert => 2,
        // EVMC only permits gas on success or revert. These pre-execution
        // failures return the entire child allowance and no result data.
        InstrStop::CallTooDeep | InstrStop::OutOfFunds | InstrStop::NonceOverflow => 2,
        s if s.is_out_of_gas() => 3,
        _ => 1,
    };
    out.left = r.gas.remaining() as i64;
    out.refund = r.gas.refunded();
    out.address = r.created_address.unwrap_or_default();
    if !r.output.is_empty() && !(child.kind.is_create() && r.stop.is_success()) {
        out.size = r.output.len();
        out.output = Box::into_raw(r.output.to_vec().into_boxed_slice()).cast::<u8>();
        out.release = Some(release);
    }
    out
}
static AUDIT: LazyLock<bool> = LazyLock::new(|| std::env::var_os("COVERAGE").is_some());
thread_local! {
    static HOST_COUNTS: std::cell::Cell<[u64; 6]> = const { std::cell::Cell::new([0; 6]) };
    static FRAMES: std::cell::Cell<u64> = const {std::cell::Cell::new(0)};
    static DEPTH: std::cell::Cell<u16> = const {std::cell::Cell::new(0)};
    static DIGEST: std::cell::Cell<B256> = const {std::cell::Cell::new(B256::ZERO)};
}
fn callback(index: usize) {
    if *AUDIT {
        let mut counts = HOST_COUNTS.get();
        counts[index] += 1;
        HOST_COUNTS.set(counts);
    }
}
fn record(
    i: &Interpreter<'_, '_, BaseEvmTypes>,
    stock: bool,
    revision: i32,
    gas: u64,
    stop: InstrStop,
) {
    if i.message().depth != 0 {
        return;
    }
    static FILE: LazyLock<Option<File>> = LazyLock::new(|| {
        std::env::var_os("COVERAGE").map(|p| {
            OpenOptions::new()
                .create(true)
                .append(true)
                .open(p)
                .expect("coverage")
        })
    });
    let Some(mut file) = FILE.as_ref() else {
        return;
    };
    let m = i.message();
    let to = m.destination;
    let system = m.caller == alloy_primitives::address!("fffffffffffffffffffffffffffffffffffffffe");
    let (engine, backend) = if stock {
        ("stock", "evm2")
    } else {
        ("guillotine", "evmc")
    };
    let fusion = if stock {
        "n/a"
    } else if std::env::var("FUSION").as_deref() == Ok("0") {
        "0"
    } else {
        "1"
    };
    let left = if stop.is_halt() {
        0
    } else {
        i.gas().remaining()
    };
    let refund = if stop.is_success() {
        i.gas().refunded()
    } else {
        0
    };
    let output = alloy_primitives::hex::encode_prefixed(i.output());
    let keccak = if stock {
        -2
    } else {
        unsafe { reth_keccak_state() }
    };
    let [sstore, tstore, logs, calls, creates, delegated] = HOST_COUNTS.get();
    let frames = FRAMES.get();
    let depth = DEPTH.get();
    let stack = unsafe { reth_stack_size() };
    let digest = DIGEST.get();
    let status = if stop.is_out_of_gas() {
        "out_of_gas"
    } else if stop.is_success() {
        "success"
    } else if stop == InstrStop::Revert {
        "revert"
    } else {
        "halt"
    };
    let line = format!(
        r#"{{"engine":"{engine}","backend":"{backend}","fusion":"{fusion}","system":{system},"keccak":{keccak},"sstore":{sstore},"tstore":{tstore},"logs":{logs},"calls":{calls},"creates":{creates},"delegated":{delegated},"frames":{frames},"max_depth":{depth},"stack":{stack},"children":"{digest}","to":"{to}","gas":{gas},"left":{left},"refund":{refund},"revision":{revision},"status":"{status}","stop":"{stop:?}","output":"{output}"}}"#
    );
    file.write_all(format!("{line}\n").as_bytes())
        .expect("coverage");
}
impl InterpreterRunner<BaseEvmTypes> for Guillotine {
    fn supports(&self, _: &ExecutionConfig<BaseEvmTypes>) -> bool {
        true
    }
    fn run<'a, 'b>(
        &self,
        i: &mut Interpreter<'a, 'b, BaseEvmTypes>,
        host: &mut Evm<'b, BaseEvmTypes>,
    ) -> Option<InstrStop> {
        let gas = i.gas().remaining();
        let revision = match host.config_spec_id() {
            SpecId::PRAGUE => 13,
            SpecId::OSAKA => 14,
            _ => 0,
        };
        if i.message().depth == 0 {
            if unsafe { reth_stack_size() } < 128 * 1024 * 1024 {
                return Some(i.fail(fatal("insufficient native stack for EVMC reentry")));
            }
            if *AUDIT {
                HOST_COUNTS.set([0; 6]);
            }
            FRAMES.set(0);
            DEPTH.set(0);
            DIGEST.set(B256::ZERO);
        }
        let stop = if self.stock {
            match i.run(host) {
                Ok(stop) => stop,
                Err(e) => {
                    eprintln!("Reth frame execution error: {e}");
                    return Some(i.fail(e));
                }
            }
        } else {
            match execute(i, host, gas, revision) {
                Ok(stop) => stop,
                Err(e) => {
                    eprintln!("Reth frame execution error: {e}");
                    return Some(i.fail(e));
                }
            }
        };
        // The same binary runs parity checks and timed measurements. Timed
        // workers have no coverage file, child digest, formatting or writes.

        if !*AUDIT {
            return Some(stop);
        }
        FRAMES.set(FRAMES.get() + 1);
        let m = i.message();
        DEPTH.set(DEPTH.get().max(m.depth));
        if m.depth != 0 {
            let mut h = alloy_primitives::Keccak256::new();
            h.update(DIGEST.get());
            h.update(m.depth.to_be_bytes());
            h.update(m.destination);
            h.update(m.code_address);
            h.update(gas.to_be_bytes());
            h.update(
                if stop.is_halt() {
                    0
                } else {
                    i.gas().remaining()
                }
                .to_be_bytes(),
            );
            h.update(
                if stop.is_success() {
                    i.gas().refunded()
                } else {
                    0
                }
                .to_be_bytes(),
            );
            h.update([if stop.is_success() {
                0u8
            } else if stop == InstrStop::Revert {
                2
            } else if stop.is_out_of_gas() {
                3
            } else {
                1
            }]);
            h.update(i.output());
            DIGEST.set(h.finalize());
        }
        record(i, self.stock, revision, gas, stop);
        Some(stop)
    }
}
fn fatal(msg: &str) -> ExecutionError {
    ExecutionError::Fatal(msg.to_owned().into())
}
fn execute<'a, 'b>(
    i: &mut Interpreter<'a, 'b, BaseEvmTypes>,
    host: &mut Evm<'b, BaseEvmTypes>,
    gas: u64,
    revision: i32,
) -> Result<InstrStop, ExecutionError> {
    let m = i.message();
    let code = i.original_bytecode_slice();
    let input = i.input();
    if revision == 0 || gas > i64::MAX as u64 || host.version().memory_limit != 100 * 1024 * 1024 {
        return Err(fatal("unsupported EVMC revision, gas or memory limit"));
    }
    // Reth has already created the account. Execute raw initcode with empty
    // calldata as a frame, so only Reth validates/deposits runtime code.
    let msg = Message12 {
        kind: 0,
        flags: u32::from(m.is_static()),
        depth: m.depth.into(),
        gas: gas as i64,
        recipient: m.destination,
        sender: m.caller,
        input: input.as_ptr(),
        len: input.len(),
        value: bytes(m.value),
        salt: m.salt,
        code_address: m.code_address,
        code: code.as_ptr(),
        size: code.len(),
    };
    let mut context = Ctx {
        host,
        error: None,
        hashes: Vec::new(),
        depth: m.depth,
        caller: m.caller,
        value: m.value,
        destroyed: false,
        wb_static: m.is_static(),
        authority: None,
        sized: None,
    };
    let r = unsafe { reth_execute(&HOST, ptr::from_mut(&mut context).cast(), revision, &msg) };
    // Copy return data before the VM releases its allocation, including on host errors.
    let result = (|| {
        if let Some(error) = context.error.take() {
            return Err(error);
        }
        if r.left < 0
            || r.left as u64 > gas
            || r.size > u32::MAX as usize
            || (r.size > 0 && r.output.is_null())
            || (r.status != 0 && r.refund != 0)
            || (r.status > 2 && (r.left != 0 || r.size != 0))
        {
            return Err(fatal("invalid EVMC result"));
        }
        let stop = match r.status {
            0 if context.destroyed => InstrStop::SelfDestruct,
            0 if r.size == 0 => InstrStop::Stop,
            0 => InstrStop::Return,
            2 => InstrStop::Revert,
            3 => InstrStop::OutOfGas,
            4 => InstrStop::InvalidFEOpcode,
            5 => InstrStop::OpcodeNotFound,
            6 => InstrStop::StackOverflow,
            7 => InstrStop::StackUnderflow,
            8 => InstrStop::InvalidJump,
            9 => InstrStop::OutOfOffset,
            11 => InstrStop::StateChangeDuringStaticCall,
            code => return Err(fatal(&format!("unrepresentable EVMC status {code}"))),
        };
        if r.size > 0 {
            let output = unsafe { borrowed(r.output, r.size) };
            if let Err(stop) = i.memory_mut().resize(0, r.size) {
                return Ok(stop);
            }
            i.memory_mut().set(0, output);
            i.set_output(0..r.size as u32);
        }
        i.gas_mut().set_remaining(r.left as u64);
        i.gas_mut().set_refunded(r.refund);
        Ok(stop)
    })();
    if let Some(free) = r.release {
        unsafe { free(&r) }
    }
    result
}

// EVMC write-back v1 uses synchronous callbacks. All words are big-endian
// byte arrays. No state handle or key reference can outlive one callback.
#[unsafe(no_mangle)]
extern "C" fn reth_wb_load(
    c: &mut Ctx<'_, '_>,
    address: &A,
    key: &B,
    original: &mut B,
    current: &mut B,
) -> i32 {
    if c.error.is_some() {
        return -1;
    }
    let storage = checked!(c, c.host.state_mut().storage(address), -1);
    let mut slot = checked!(c, storage.into_slot(word(key)), -1);
    let cold = slot.warm();
    *original = bytes(slot.original());
    *current = bytes(slot.current());
    i32::from(!cold)
}

#[unsafe(no_mangle)]
extern "C" fn reth_wb_apply(
    c: &mut Ctx<'_, '_>,
    address: &A,
    records: *const [B; 3],
    count: usize,
) -> i32 {
    if c.error.is_some() {
        return 0;
    }
    if c.wb_static || records.is_null() || !(1..=64).contains(&count) {
        c.fail("invalid write-back publication");
        return 0;
    }
    // SAFETY: The bridge borrows count triples of 32-byte arrays, aligned to 1,
    // until this call returns. No pointer is retained by the EVM.
    let batch = unsafe { std::slice::from_raw_parts(records, count) };
    for [key, expected, next] in batch {
        let storage = checked!(c, c.host.state_mut().storage(address), 0);
        let mut slot = checked!(c, storage.into_slot(word(key)), 0);
        if !slot.is_warm() || slot.current() != word(expected) || expected == next {
            c.fail("write-back expected current value or warmth mismatch");
            return 0;
        }
        // All writes are journaled by the same checkpoint as the frame. A
        // failed batch poisons the whole frame. Refunds belong to Guillotine.
        let _ = slot.write(word(next));
        callback(0);
    }
    1
}

const _: () = assert!(std::mem::align_of::<B>() == 1 && std::mem::size_of::<[B; 3]>() == 96);
