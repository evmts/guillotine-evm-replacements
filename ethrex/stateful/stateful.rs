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
    hashes: *const H256,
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
    let m = unsafe { state_mode() };
    STATE_MODE_CACHE.store(if m != 0 { 1 } else { 0 }, Ordering::Release);
    m != 0
}

#[inline(always)]
unsafe fn state_bytes<'a>(p: *const u8, n: usize) -> &'a [u8] {
    if n == 0 {
        &[]
    } else {
        unsafe { std::slice::from_raw_parts(p, n) }
    }
}

#[inline(always)]
unsafe fn vm_mut<'a>(user: P) -> &'a mut VM<'a> {
    unsafe { &mut *user.cast::<VM<'a>>() }
}

// Never unwind across the C boundary. A database error invalidates this process.
unsafe extern "C" fn state_wb_load(
    user: P,
    addr: *const [u8; 20],
    key: *const [u8; 32],
    original: *mut [u8; 32],
    current: *mut [u8; 32],
) -> i32 {
    let vm = unsafe { vm_mut(user) };
    let address = Address::from(unsafe { *addr });
    if address != vm.current_call_frame.to {
        return -1;
    }
    let (cur, orig, cold) = vm
        .access_storage_slot_for_sstore(address, H256(unsafe { *key }))
        .expect("EVMC client database error");
    unsafe {
        *original = orig.to_big_endian();
        *current = cur.to_big_endian();
    }
    i32::from(!cold)
}

unsafe extern "C" fn state_wb_apply(
    user: P,
    addr: *const [u8; 20],
    records: *const u8,
    count: usize,
) -> i32 {
    let vm = unsafe { vm_mut(user) };
    let address = Address::from(unsafe { *addr });
    if address != vm.current_call_frame.to
        || vm.current_call_frame.is_static
        || !(1..=64).contains(&count)
    {
        return 0;
    }
    let recs = unsafe { std::slice::from_raw_parts(records.cast::<[[u8; 32]; 3]>(), count) };
    for [slot, expected, next] in recs {
        let key = H256(*slot);
        let cur = vm
            .get_storage_value(address, key)
            .expect("EVMC client database error");
        if cur != U256::from_big_endian(expected) {
            return 0;
        }
        vm.update_account_storage(
            address,
            key,
            U256::from_big_endian(slot),
            U256::from_big_endian(next),
            cur,
        )
        .expect("EVMC client database error");
    }
    1
}

unsafe extern "C" fn state_call_cb(user: P, m: *const StateMsg, r: *mut StateRet) {
    let vm = unsafe { vm_mut(user) };
    vm.state_child(unsafe { &*m }, unsafe { &mut *r })
        .expect("EVMC client database error");
}

unsafe extern "C" fn state_tx_cb(user: P, out: *mut StateTx) {
    let vm = unsafe { vm_mut(user) };
    let t = unsafe { &mut *out };
    let e = &vm.env;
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

unsafe extern "C" fn state_access_account_cb(user: P, addr: *const [u8; 20]) -> i32 {
    let vm = unsafe { vm_mut(user) };
    i32::from(!vm.substate.add_accessed_address(Address::from(unsafe { *addr })))
}

unsafe extern "C" fn state_account_exists_cb(user: P, addr: *const [u8; 20]) -> i32 {
    let vm = unsafe { vm_mut(user) };
    i32::from(
        !vm.db
            .get_account(Address::from(unsafe { *addr }))
            .expect("EVMC client database error")
            .is_empty(),
    )
}

unsafe extern "C" fn state_get_balance_cb(user: P, addr: *const [u8; 20], out: *mut [u8; 32]) {
    let vm = unsafe { vm_mut(user) };
    let bal = vm
        .db
        .get_account(Address::from(unsafe { *addr }))
        .expect("EVMC client database error")
        .info
        .balance
        .to_big_endian();
    unsafe { *out = bal };
}

unsafe extern "C" fn state_get_code_size_cb(user: P, addr: *const [u8; 20]) -> usize {
    let vm = unsafe { vm_mut(user) };
    vm.db
        .get_code_length(Address::from(unsafe { *addr }))
        .expect("EVMC client database error")
}

unsafe extern "C" fn state_get_code_hash_cb(user: P, addr: *const [u8; 20], out: *mut [u8; 32]) {
    let vm = unsafe { vm_mut(user) };
    let account = vm
        .db
        .get_account(Address::from(unsafe { *addr }))
        .expect("EVMC client database error");
    unsafe {
        *out = if account.is_empty() {
            [0; 32]
        } else {
            account.info.code_hash.0
        };
    }
}

unsafe extern "C" fn state_copy_code_cb(
    user: P,
    addr: *const [u8; 20],
    offset: usize,
    buf: *mut u8,
    size: usize,
) -> usize {
    let vm = unsafe { vm_mut(user) };
    let code = vm
        .db
        .get_account_code(Address::from(unsafe { *addr }))
        .expect("EVMC client database error")
        .code();
    let n = code.len().saturating_sub(offset).min(size);
    if n > 0 {
        unsafe { std::ptr::copy_nonoverlapping(code.as_ptr().add(offset), buf, n) };
    }
    n
}

unsafe extern "C" fn state_selfdestruct_cb(
    user: P,
    addr: *const [u8; 20],
    beneficiary: *const [u8; 20],
) -> i32 {
    let vm = unsafe { vm_mut(user) };
    let from = Address::from(unsafe { *addr });
    let to = Address::from(unsafe { *beneficiary });
    let balance = vm
        .db
        .get_account(from)
        .expect("EVMC client database error")
        .info
        .balance;
    vm.transfer(from, to, balance)
        .expect("EVMC client database error");
    if vm.substate.is_account_created(&from) {
        vm.get_account_mut(from)
            .expect("EVMC client database error")
            .info
            .balance = U256::zero();
        return i32::from(vm.substate.add_selfdestruct(from));
    }
    0
}

unsafe extern "C" fn state_get_block_hash_cb(user: P, number: i64, out: *mut [u8; 32]) {
    let vm = unsafe { vm_mut(user) };
    let num = number as u64;
    if number >= 0 && num < vm.env.block_number && vm.env.block_number - num <= 256 {
        let h = vm
            .db
            .store
            .get_block_hash(num)
            .expect("EVMC client database error")
            .0;
        unsafe { *out = h };
    }
}

unsafe extern "C" fn state_emit_log_cb(
    user: P,
    addr: *const [u8; 20],
    data: *const u8,
    data_size: usize,
    topics_ptr: *const u8,
    topics_count: usize,
) {
    let vm = unsafe { vm_mut(user) };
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
    vm.substate.add_log(Log {
        address: Address::from(unsafe { *addr }),
        topics: topics.into(),
        data: log_data,
    });
}

unsafe extern "C" fn state_get_transient_cb(
    user: P,
    addr: *const [u8; 20],
    key: *const [u8; 32],
    out: *mut [u8; 32],
) {
    let vm = unsafe { vm_mut(user) };
    let v = vm
        .substate
        .get_transient(&Address::from(unsafe { *addr }), &U256::from_big_endian(unsafe { &*key }))
        .to_big_endian();
    unsafe { *out = v };
}

unsafe extern "C" fn state_set_transient_cb(
    user: P,
    addr: *const [u8; 20],
    key: *const [u8; 32],
    val: *const [u8; 32],
) {
    let vm = unsafe { vm_mut(user) };
    vm.substate.set_transient(
        &Address::from(unsafe { *addr }),
        &U256::from_big_endian(unsafe { &*key }),
        U256::from_big_endian(unsafe { &*val }),
    );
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
        // Keep ref-counted backing buffers alive independently of self as
        // callbacks push and pop frames and can reallocate call_frames.
        let f = &self.current_call_frame;
        let code = f.bytecode.clone();
        let calldata = f.calldata.clone();
        let mut m = StateMsg {
            kind: if f.is_create { 3 } else { 0 },
            flags: f.is_static.into(),
            depth: f.depth as i32,
            gas: f.gas_remaining,
            recipient: f.to.0,
            sender: f.msg_sender.0,
            input: std::ptr::null(),
            len: 0,
            value: f.msg_value.to_big_endian(),
            salt: [0; 32],
            target: f.code_address.0,
            code: code.code().as_ptr(),
            size: code.code().len(),
        };
        let mut r = StateRet::default();
        calldata.with_slice(|input| {
            m.input = input.as_ptr();
            m.len = input.len();
            unsafe {
                state_run_v2(
                    std::ptr::from_mut(self).cast(),
                    &STATE_VTABLE,
                    STATE_EVMC_OSAKA,
                    &mut m,
                    &mut r,
                )
            }
        })?;
        self.current_call_frame.gas_remaining = r.left;
        self.current_call_frame.output = if r.len == 0 {
            Bytes::new()
        } else {
            Bytes::copy_from_slice(unsafe { state_bytes(r.data, r.len) })
        };
        if !r.release.is_null() {
            unsafe { state_free(&mut r) };
        }
        let result = match r.status {
            0 => self.handle_opcode_result()?,
            2 => self.handle_opcode_error(VMError::RevertOpcode)?,
            s => self.handle_opcode_error(
                match s {
                    3 => ExceptionalHalt::OutOfGas,
                    4 | 5 => ExceptionalHalt::InvalidOpcode,
                    6 => ExceptionalHalt::StackOverflow,
                    7 => ExceptionalHalt::StackUnderflow,
                    8 => ExceptionalHalt::InvalidJump,
                    9 => ExceptionalHalt::OutOfBounds,
                    11 => ExceptionalHalt::OpcodeNotAllowedInStaticContext,
                    _ => panic!("unsupported EVMC halt {s}"),
                }
                .into(),
            )?,
        };
        Ok((result, r.refund))
    }

    fn state_child(&mut self, m: &StateMsg, r: &mut StateRet) -> Result<(), VMError> {
        let sender = Address::from(m.sender);
        let value = U256::from_big_endian(&m.value);
        let input = unsafe { state_bytes(m.input, m.len) };
        let gas = m.gas as u64;
        let depth = self.current_call_frame.depth;
        assert_eq!(depth + 1, m.depth as usize);
        // Use the client's normal return handling, with zero output range.
        // EVMC already computed the EIP-150 split and owns parent gas.
        let saved = self.current_call_frame.gas_remaining;
        self.current_call_frame.gas_remaining = 0;
        self.current_call_frame.sub_return_data = Bytes::new();
        if m.kind >= 3 {
            let nonce = self.db.get_account(sender)?.info.nonce;
            if nonce == u64::MAX {
                r.status = 1;
                r.left = m.gas;
                self.current_call_frame.gas_remaining = saved;
                return Ok(());
            }
            let target = if m.kind == 3 {
                ethrex_common::evm::calculate_create_address(sender, nonce)
            } else {
                crate::utils::calculate_create2_address(sender, input, U256::from_big_endian(&m.salt))?
            };
            self.substate.add_accessed_address(target);
            self.increment_account_nonce(sender)?;
            if self.get_account_mut(target)?.create_would_collide() {
                r.status = 1;
                self.current_call_frame.gas_remaining = saved;
                return Ok(());
            }
            let mut init = self.initcode_pool.pop().unwrap_or_default();
            init.set(input);
            let mut stack = self.stack_pool.pop().unwrap_or_default();
            stack.clear();
            let memory = self.current_call_frame.memory.next_memory();
            self.add_callframe(CallFrame::new(
                sender,
                target,
                target,
                Code::from_initcode_buffer(init),
                value,
                CallData::default(),
                false,
                gas,
                depth + 1,
                true,
                true,
                0,
                0,
                stack,
                memory,
            ));
            self.increment_account_nonce(target)?;
            self.transfer(sender, target, value)?;
            self.substate.push_backup();
            self.substate.add_created_account(target);
            r.created = target.0;
        } else {
            let target = Address::from(m.target);
            let to = Address::from(m.recipient);
            // Guillotine charged both accesses and resolved one hop.
            let delegated = m.flags & 2 != 0;
            let code = if !delegated && self.address_is_precompile(&target) {
                unsafe { state_native(1) };
                None
            } else if self.db.get_account(target)?.has_code() {
                Some(self.db.get_account_code(target)?.clone())
            } else {
                None
            };
            let calldata = if input.is_empty() {
                Bytes::new()
            } else {
                Bytes::copy_from_slice(input)
            };
            self.generic_call(
                gas,
                value,
                sender,
                to,
                target,
                m.kind == 0,
                m.flags & 1 != 0,
                calldata.into(),
                0,
                0,
                code,
                delegated,
                false,
                (m.kind == 2).then_some(target),
            )?;
        }
        if self.current_call_frame.depth > depth {
            let (result, refund) = self.state_frame()?;
            r.status = if result.is_success() {
                r.refund = refund;
                0
            } else if matches!(result.result, TxResult::Revert(VMError::RevertOpcode)) {
                2
            } else {
                1
            };
            self.handle_return(&result)?;
        } else {
            r.status = 1;
        }
        let f = &mut self.current_call_frame;
        if !f.stack.pop1()?.is_zero() {
            r.status = 0;
        }
        r.left = f.gas_remaining;
        f.gas_remaining = saved;
        if !f.sub_return_data.is_empty() {
            unsafe { state_output(r, f.sub_return_data.as_ptr(), f.sub_return_data.len()) };
        }
        Ok(())
    }
}
