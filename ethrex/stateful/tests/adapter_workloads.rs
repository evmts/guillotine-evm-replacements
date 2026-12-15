use bytes::Bytes;
use ethrex_common::{
    Address, H256, U256,
    types::{
        Account, AccountState, ChainConfig, Code, CodeMetadata, EIP1559Transaction, Fork,
        Transaction, TxKind,
    },
};
use ethrex_crypto::NativeCrypto;
use ethrex_levm::{
    db::{Database, gen_db::GeneralizedDatabase},
    environment::{EVMConfig, Environment},
    errors::DatabaseError,
    tracing::LevmCallTracer,
    vm::{VM, VMType},
};
use rustc_hash::FxHashMap;
use std::{collections::BTreeMap, sync::Arc, time::Instant};

struct MockStore;
impl Database for MockStore {
    fn get_account_state(&self, _: Address) -> Result<AccountState, DatabaseError> {
        Ok(AccountState::default())
    }
    fn get_storage_value(&self, _: Address, _: H256) -> Result<U256, DatabaseError> {
        Ok(U256::zero())
    }
    fn get_block_hash(&self, n: u64) -> Result<H256, DatabaseError> {
        let mut h = [0u8; 32];
        h[24..32].copy_from_slice(&n.to_be_bytes());
        h[0] = 0xbb;
        Ok(H256(h))
    }
    fn get_chain_config(&self) -> Result<ChainConfig, DatabaseError> {
        Ok(ChainConfig::default())
    }
    fn get_account_code(&self, _: H256) -> Result<Code, DatabaseError> {
        Ok(Code::default())
    }
    fn get_code_metadata(&self, _: H256) -> Result<CodeMetadata, DatabaseError> {
        Ok(CodeMetadata { length: 0 })
    }
}

fn addr(id: u64) -> Address {
    Address::from_low_u64_be(id)
}

fn slot(k: u64) -> H256 {
    H256::from_low_u64_be(k)
}

fn mk_acct(bal: u128, code: Vec<u8>, nonce: u64, storage: &[(u64, u64)]) -> Account {
    let mut st = FxHashMap::default();
    for &(k, v) in storage {
        st.insert(slot(k), U256::from(v));
    }
    Account::new(
        U256::from(bal),
        Code::from_bytecode(Bytes::from(code), &NativeCrypto),
        nonce,
        st,
    )
}

fn mk_env(sender: Address, nonce: u64, gas_limit: u64) -> Environment {
    let fork = Fork::BPO2;
    Environment {
        origin: sender,
        coinbase: addr(0xccc),
        block_number: 500,
        timestamp: 1_700_000_000,
        gas_price: U256::from(10u64),
        base_fee_per_gas: U256::from(5u64),
        base_blob_fee_per_gas: U256::from(2u64),
        prev_randao: Some(H256::from_low_u64_be(0xdeadbeef)),
        tx_blob_hashes: vec![H256::from_low_u64_be(0x1234)],
        chain_id: U256::one(),
        tx_nonce: nonce,
        gas_limit,
        block_gas_limit: 60_000_000,
        config: EVMConfig::new(fork, EVMConfig::canonical_values(fork)),
        ..Default::default()
    }
}

fn db_digest(db: &GeneralizedDatabase) -> String {
    let mut accts: BTreeMap<Address, String> = BTreeMap::new();
    for (&a, acc) in &db.current_accounts_state {
        let mut slots: BTreeMap<H256, U256> = BTreeMap::new();
        for (&k, &v) in &acc.storage {
            if !v.is_zero() {
                slots.insert(k, v);
            }
        }
        let s_str: Vec<String> = slots
            .iter()
            .map(|(k, v)| format!("{:x}={:x}", k, v))
            .collect();
        accts.insert(
            a,
            format!(
                "b={:x},n={},ch={:x},st={:?},ex={},s=[{}]",
                acc.info.balance,
                acc.info.nonce,
                acc.info.code_hash,
                acc.status,
                acc.exists,
                s_str.join(",")
            ),
        );
    }
    let mut parts = Vec::new();
    for (a, s) in accts {
        parts.push(format!("{:x}:{{{}}}", a, s));
    }
    parts.join(";")
}

fn run_one(
    name: &str,
    cache: FxHashMap<Address, Account>,
    to: TxKind,
    value: u128,
    data: Vec<u8>,
    gas_limit: u64,
    stateless: bool,
) {
    let sender = addr(0x1000);
    let mut db = GeneralizedDatabase::new_with_account_state(Arc::new(MockStore), cache);
    let pre_digest = db_digest(&db);
    let tx = Transaction::EIP1559Transaction(EIP1559Transaction {
        to,
        value: U256::from(value),
        data: Bytes::from(data),
        gas_limit,
        max_fee_per_gas: 20,
        max_priority_fee_per_gas: 5,
        nonce: 0,
        chain_id: 1,
        ..Default::default()
    });
    let env = mk_env(sender, 0, gas_limit);
    let mut vm = VM::new(
        env,
        &mut db,
        &tx,
        LevmCallTracer::disabled(),
        VMType::L1,
        &NativeCrypto,
        None,
    )
    .unwrap();
    let report = if stateless {
        vm.stateless_execute().unwrap()
    } else {
        vm.execute().unwrap()
    };
    let al_str = if stateless {
        let al = vm.substate.make_access_list();
        al.iter()
            .map(|e| {
                let ks: Vec<String> = e.storage_keys.iter().map(|k| format!("{:x}", k)).collect();
                format!("{:x}:[{}]", e.address, ks.join(","))
            })
            .collect::<Vec<_>>()
            .join("|")
    } else {
        String::new()
    };
    drop(vm);
    let post_digest = db_digest(&db);
    if stateless {
        let ups = db.get_state_transitions_tx().unwrap();
        assert!(
            ups.is_empty(),
            "{name}: stateless_execute left state transitions: {ups:?}"
        );
        // Verify pre-existing accounts were completely restored
        for part in pre_digest.split(';') {
            if !part.is_empty() {
                assert!(
                    post_digest.split(';').any(|p| p == part),
                    "{name}: stateless_execute did not restore {part}\npost={post_digest}"
                );
            }
        }
    }
    let logs_str: Vec<String> = report
        .logs
        .iter()
        .map(|l| {
            let ts: Vec<String> = l.topics.iter().map(|t| format!("{:x}", t)).collect();
            format!("{:x}[{}]:{:x}", l.address, ts.join(","), l.data)
        })
        .collect();
    let trans_str = if !stateless {
        let mut ups = db.get_state_transitions_tx().unwrap();
        ups.sort_by_key(|u| u.address);
        ups.iter()
            .map(|u| {
                let mut st: Vec<_> = u.added_storage.iter().collect();
                st.sort_by_key(|(k, _)| *k);
                let ss: Vec<String> = st.iter().map(|(k, v)| format!("{:x}={:x}", k, v)).collect();
                format!(
                    "{:x}(rem={},rs={},inf={},c={},s=[{}])",
                    u.address,
                    u.removed,
                    u.removed_storage,
                    u.info
                        .as_ref()
                        .map(|i| format!("{:x}/{}/{:x}", i.balance, i.nonce, i.code_hash))
                        .unwrap_or_default(),
                    u.code.as_ref().map(|c| c.len()).unwrap_or(0),
                    ss.join(",")
                )
            })
            .collect::<Vec<_>>()
            .join("|")
    } else {
        String::new()
    };
    println!(
        "PARITY {name} res={:?} gas={} spent={} ref={} out={:x} logs=[{}] al=[{}] db=[{}] tr=[{}]",
        report.result,
        report.gas_used,
        report.gas_spent,
        report.gas_refunded,
        report.output,
        logs_str.join("|"),
        al_str,
        post_digest,
        trans_str
    );
}

// Bytecode builder helpers
fn push1(c: &mut Vec<u8>, v: u8) {
    c.push(0x60);
    c.push(v);
}
fn push2(c: &mut Vec<u8>, v: u16) {
    c.push(0x61);
    c.push((v >> 8) as u8);
    c.push((v & 0xff) as u8);
}

// Emit a CALL(gas=gas_left, to=target_id, val=val, in_off, in_len, out_off, out_len)
fn emit_call(
    c: &mut Vec<u8>,
    target_id: u16,
    val: u8,
    in_off: u8,
    in_len: u8,
    out_off: u8,
    out_len: u8,
) {
    push1(c, out_len);
    push1(c, out_off);
    push1(c, in_len);
    push1(c, in_off);
    push1(c, val);
    push2(c, target_id);
    c.push(0x5a); // GAS
    c.push(0xf1); // CALL
}

fn run_parity_suite() {
    let sender = addr(0x1000);
    let base_cache = || {
        let mut m = FxHashMap::default();
        m.insert(sender, mk_acct(10_000_000_000_000_000_000, vec![], 0, &[]));
        m
    };

    // 1. revert_top_state: SSTORE + LOG1 + TSTORE + value CALL to child(SSTORE) + REVERT(64B)
    {
        let mut m = base_cache();
        let mut child = Vec::new();
        push1(&mut child, 0xaa);
        push1(&mut child, 1);
        child.push(0x55); // SSTORE(1, 0xaa)
        child.push(0x00);
        let mut root = Vec::new();
        push1(&mut root, 0x77);
        push1(&mut root, 0);
        root.push(0x55); // SSTORE(0, 0x77)
        push1(&mut root, 0x88);
        push1(&mut root, 2);
        root.push(0x5d); // TSTORE(2, 0x88)
        push1(&mut root, 0x55);
        push1(&mut root, 0);
        root.push(0x52); // MSTORE(0, 0x55)
        push1(&mut root, 0x11);
        push1(&mut root, 32);
        push1(&mut root, 0);
        root.push(0xa1); // LOG1
        emit_call(&mut root, 0x43, 50, 0, 0, 0, 0);
        root.push(0x50);
        push1(&mut root, 64);
        push1(&mut root, 0);
        root.push(0xfd); // REVERT(0, 64)
        m.insert(addr(0x42), mk_acct(1000, root, 1, &[(0, 5)]));
        m.insert(addr(0x43), mk_acct(100, child, 1, &[]));
        run_one(
            "revert_top_state",
            m,
            TxKind::Call(addr(0x42)),
            0,
            vec![],
            1_000_000,
            false,
        );
    }

    // 2. halt_top_invalid: SSTORE + value CALL + INVALID (0xFE)
    {
        let mut m = base_cache();
        let child = vec![0x60, 9, 0x60, 0, 0x55, 0x00];
        let mut root = Vec::new();
        push1(&mut root, 99);
        push1(&mut root, 0);
        root.push(0x55);
        emit_call(&mut root, 0x43, 25, 0, 0, 0, 0);
        root.push(0x50);
        root.push(0xfe); // INVALID
        m.insert(addr(0x42), mk_acct(1000, root, 1, &[]));
        m.insert(addr(0x43), mk_acct(100, child, 1, &[]));
        run_one(
            "halt_top_invalid",
            m,
            TxKind::Call(addr(0x42)),
            0,
            vec![],
            500_000,
            false,
        );
    }

    // 3. caught_nested_revert_warmth: child warms cold addr 0x99 + cold slot 0x77 + TSTORE + LOG + REVERT;
    //    parent then probes BALANCE(0x99), SLOAD(0x77), TLOAD(5) -> exact EIP-2929 cold gas & rollback!
    {
        let mut m = base_cache();
        let mut child = Vec::new();
        push2(&mut child, 0x99);
        child.push(0x31);
        child.push(0x50); // BALANCE(0x99) warms 0x99
        push1(&mut child, 0x77);
        child.push(0x54);
        child.push(0x50); // SLOAD(0x77) warms (0x43, 0x77)
        push1(&mut child, 0xef);
        push1(&mut child, 0x77);
        child.push(0x55); // SSTORE(0x77, 0xef)
        push1(&mut child, 0xcd);
        push1(&mut child, 5);
        child.push(0x5d); // TSTORE(5, 0xcd)
        push1(&mut child, 0);
        push1(&mut child, 0);
        child.push(0xa0); // LOG0
        push1(&mut child, 0xab);
        push1(&mut child, 0);
        child.push(0x52);
        push1(&mut child, 32);
        push1(&mut child, 0);
        child.push(0xfd); // REVERT(0, 32)

        // child2 reads slot 0x77 of 0x43 after child1 reverted -> must be COLD (2100 gas) and value 3!
        let mut root = Vec::new();
        push1(&mut root, 0x11);
        push1(&mut root, 5);
        root.push(0x5d); // TSTORE(5, 0x11)
        emit_call(&mut root, 0x43, 77, 0, 0, 0, 32); // call child (reverts!)
        // Check BALANCE(0x99) -> must be COLD (2600 gas)!
        push2(&mut root, 0x99);
        root.push(0x31);
        // Check TLOAD(5) -> must still be 0x11!
        push1(&mut root, 5);
        root.push(0x5c);
        // Return success flag + balance + tload
        push1(&mut root, 64);
        root.push(0x52);
        push1(&mut root, 32);
        root.push(0x52);
        push1(&mut root, 0);
        root.push(0x52);
        push1(&mut root, 96);
        push1(&mut root, 0);
        root.push(0xf3);

        m.insert(addr(0x42), mk_acct(1000, root, 1, &[]));
        m.insert(addr(0x43), mk_acct(500, child, 1, &[(0x77, 3)]));
        m.insert(addr(0x99), mk_acct(1234, vec![], 0, &[]));
        run_one(
            "caught_nested_revert_warmth",
            m,
            TxKind::Call(addr(0x42)),
            0,
            vec![],
            1_000_000,
            false,
        );
    }

    // 4. sstore_original_across_revert: slot 0 starts at 5 -> parent writes 10 -> child writes 20 & reverts -> parent restores 5
    {
        let mut m = base_cache();
        // child is DELEGATECALLed so it writes parent's slot 0 to 20 then reverts
        let child = vec![0x60, 20, 0x5f, 0x55, 0x5f, 0x5f, 0xfd];
        let mut root = Vec::new();
        push1(&mut root, 10);
        root.push(0x5f);
        root.push(0x55); // 5 -> 10
        // DELEGATECALL(gas, 0x43, 0, 0, 0, 0)
        push1(&mut root, 0);
        push1(&mut root, 0);
        push1(&mut root, 0);
        push1(&mut root, 0);
        push2(&mut root, 0x43);
        root.push(0x5a);
        root.push(0xf4);
        root.push(0x50);
        // Now write 5 (back to tx-start original!) -> triggers EIP-2200 restore refund!
        push1(&mut root, 5);
        root.push(0x5f);
        root.push(0x55);
        root.push(0x5f);
        root.push(0x54);
        root.push(0x5f);
        root.push(0x52);
        push1(&mut root, 32);
        root.push(0x5f);
        root.push(0xf3);
        m.insert(addr(0x42), mk_acct(1000, root, 1, &[(0, 5)]));
        m.insert(addr(0x43), mk_acct(0, child, 1, &[]));
        run_one(
            "sstore_original_across_revert",
            m,
            TxKind::Call(addr(0x42)),
            0,
            vec![],
            1_000_000,
            false,
        );
    }

    // 5. sstore_original_across_commit: slot 0 starts at 5 -> child1 writes 10 -> child2 writes 5 -> refund!
    {
        let mut m = base_cache();
        let child1 = vec![0x60, 10, 0x5f, 0x55, 0x00];
        let child2 = vec![0x60, 5, 0x5f, 0x55, 0x00];
        let mut root = Vec::new();
        push1(&mut root, 0);
        push1(&mut root, 0);
        push1(&mut root, 0);
        push1(&mut root, 0);
        push2(&mut root, 0x43);
        root.push(0x5a);
        root.push(0xf4);
        root.push(0x50);
        push1(&mut root, 0);
        push1(&mut root, 0);
        push1(&mut root, 0);
        push1(&mut root, 0);
        push2(&mut root, 0x44);
        root.push(0x5a);
        root.push(0xf4);
        root.push(0x50);
        root.push(0x00);
        m.insert(addr(0x42), mk_acct(1000, root, 1, &[(0, 5)]));
        m.insert(addr(0x43), mk_acct(0, child1, 1, &[]));
        m.insert(addr(0x44), mk_acct(0, child2, 1, &[]));
        run_one(
            "sstore_original_across_commit",
            m,
            TxKind::Call(addr(0x42)),
            0,
            vec![],
            1_000_000,
            false,
        );
    }

    // 6. overflow_40_slots_40_addrs_20_transient: tests spill past ALL small-vec thresholds + reverted child rollback!
    {
        let mut m = base_cache();
        // Child warms 15 more addrs (0x300..0x30f), writes 15 slots (50..65), writes 10 transient (20..30), then REVERTs
        let mut child = Vec::new();
        for i in 0u16..15 {
            push2(&mut child, 0x300 + i);
            child.push(0x31);
            child.push(0x50); // BALANCE
            push1(&mut child, (i + 1) as u8);
            push1(&mut child, (50 + i) as u8);
            child.push(0x55); // SSTORE
        }
        for i in 0u8..10 {
            push1(&mut child, i + 1);
            push1(&mut child, 20 + i);
            child.push(0x5d); // TSTORE
        }
        push1(&mut child, 0);
        push1(&mut child, 0);
        child.push(0xfd); // REVERT

        let mut root = Vec::new();
        // Touch 36 cold addrs (0x200..0x224) -> spills warm_addrs (>32)
        for i in 0u16..36 {
            push2(&mut root, 0x200 + i);
            root.push(0x31);
            root.push(0x50);
        }
        // Write 30 slots (0..30) -> spills warm_slots (>24) and orig_slots (>24)
        for i in 0u8..30 {
            push1(&mut root, i + 10);
            push1(&mut root, i);
            root.push(0x55);
        }
        // Write 18 transient slots (0..18) -> spills transient (>16)
        for i in 0u8..18 {
            push1(&mut root, i + 50);
            push1(&mut root, i);
            root.push(0x5d);
        }
        // Call reverting child (adds 15 more to overflow sets, then must cleanly roll them back!)
        emit_call(&mut root, 0x43, 0, 0, 0, 0, 0);
        root.push(0x50);
        // Probe an address & slot that ONLY the reverted child touched (must be COLD again!) + a warm one (must be WARM!)
        push2(&mut root, 0x300);
        root.push(0x31);
        root.push(0x50); // COLD
        push2(&mut root, 0x205);
        root.push(0x31);
        root.push(0x50); // WARM
        push1(&mut root, 50);
        root.push(0x54);
        root.push(0x50); // COLD (on root, slot 50)
        push1(&mut root, 20);
        root.push(0x5c); // TLOAD(20) == 0
        push1(&mut root, 5);
        root.push(0x5c); // TLOAD(5) == 55
        root.push(0x01); // sum
        push1(&mut root, 0);
        root.push(0x52);
        push1(&mut root, 32);
        push1(&mut root, 0);
        root.push(0xf3);
        m.insert(addr(0x42), mk_acct(1000, root, 1, &[]));
        m.insert(addr(0x43), mk_acct(1000, child, 1, &[]));
        run_one(
            "overflow_40_slots_40_addrs_20_transient",
            m,
            TxKind::Call(addr(0x42)),
            0,
            vec![],
            5_000_000,
            false,
        );
    }

    // 7-10. Top-level CREATE: success, revert, 0xEF invalid prefix, empty code
    {
        // Runtime code: PUSH1 0x42 PUSH0 MSTORE PUSH1 32 PUSH0 RETURN (8 bytes)
        // Initcode: PUSH8 0x60425f5260205ff3 PUSH0 MSTORE PUSH1 8 PUSH1 24 RETURN
        let init_ok = vec![
            0x67, 0x60, 0x42, 0x5f, 0x52, 0x60, 0x20, 0x5f, 0xf3, 0x5f, 0x52, 0x60, 8, 0x60, 24,
            0xf3,
        ];
        run_one(
            "create_top_success",
            base_cache(),
            TxKind::Create,
            123,
            init_ok,
            1_000_000,
            false,
        );

        let init_rev = vec![
            0x60, 1, 0x5f, 0x55, 0x60, 0xee, 0x5f, 0x52, 0x60, 32, 0x5f, 0xfd,
        ];
        run_one(
            "create_top_revert",
            base_cache(),
            TxKind::Create,
            123,
            init_rev,
            1_000_000,
            false,
        );

        // Initcode returns 0xEF00 (2 bytes) -> InvalidContractPrefix
        let init_ef = vec![0x61, 0xef, 0x00, 0x5f, 0x52, 0x60, 2, 0x60, 30, 0xf3];
        run_one(
            "create_top_eof_prefix",
            base_cache(),
            TxKind::Create,
            123,
            init_ef,
            1_000_000,
            false,
        );

        // Initcode returns 0 bytes
        let init_empty = vec![0x5f, 0x5f, 0xf3];
        run_one(
            "create_top_empty",
            base_cache(),
            TxKind::Create,
            123,
            init_empty,
            1_000_000,
            false,
        );
    }

    // 11. nested_create_and_call: factory CREATEs contract, then CALLs it to increment slot 0 and return!
    {
        let mut m = base_cache();
        // Runtime (14B): PUSH0 SLOAD PUSH1 7 ADD DUP1 PUSH0 SSTORE PUSH0 MSTORE PUSH1 32 PUSH0 RETURN
        // Initcode: MSTORE runtime, RETURN(18, 14)
        let mut init = vec![
            0x6d, 0x5f, 0x54, 0x60, 7, 0x01, 0x80, 0x5f, 0x55, 0x5f, 0x52, 0x60, 32, 0x5f, 0xf3,
        ];
        init.extend_from_slice(&[0x5f, 0x52, 0x60, 14, 0x60, 18, 0xf3]); // 22 bytes
        let mut factory = Vec::new();
        // Store 22-byte initcode in memory[0..22]
        factory.push(0x75); // PUSH22
        factory.extend_from_slice(&init);
        factory.extend_from_slice(&[0x5f, 0x52]); // MSTORE(0, ...) -> bytes at [10..32]
        // CREATE(val=50, off=10, len=22)
        push1(&mut factory, 22);
        push1(&mut factory, 10);
        push1(&mut factory, 50);
        factory.push(0xf0);
        // DUP1 -> call newly created contract!
        factory.push(0x80); // dup addr
        push1(&mut factory, 32);
        push1(&mut factory, 64);
        push1(&mut factory, 0);
        push1(&mut factory, 0);
        push1(&mut factory, 0); // val
        factory.push(0x95); // SWAP6? Let's order cleanly: stack has [addr, addr]
        // Actually easier: store addr at mem[32], then build CALL args cleanly!
        let mut factory = Vec::new();
        factory.push(0x75);
        factory.extend_from_slice(&init);
        factory.extend_from_slice(&[0x5f, 0x52]);
        push1(&mut factory, 22);
        push1(&mut factory, 10);
        push1(&mut factory, 50);
        factory.push(0xf0);
        push1(&mut factory, 32);
        factory.push(0x52); // mem[32] = created_addr
        // CALL(gas, mload(32), 0, 0, 0, 64, 32)
        push1(&mut factory, 32);
        push1(&mut factory, 64);
        push1(&mut factory, 0);
        push1(&mut factory, 0);
        push1(&mut factory, 0);
        push1(&mut factory, 32);
        factory.push(0x51);
        factory.push(0x5a);
        factory.push(0xf1);
        push1(&mut factory, 0);
        factory.push(0x52); // mem[0] = call_ok
        push1(&mut factory, 96);
        push1(&mut factory, 0);
        factory.push(0xf3); // return [ok, addr, val]
        m.insert(addr(0x42), mk_acct(1000, factory, 1, &[]));
        run_one(
            "nested_create_and_call",
            m,
            TxKind::Call(addr(0x42)),
            0,
            vec![],
            1_000_000,
            false,
        );
    }

    // 12. nested_create2_and_collision: CREATE2 succeeds, second CREATE2 with same salt collides!
    {
        let mut m = base_cache();
        let init = vec![
            0x67, 0x60, 0x42, 0x5f, 0x52, 0x60, 0x20, 0x5f, 0xf3, 0x5f, 0x52, 0x60, 8, 0x60, 24,
            0xf3,
        ]; // 16B
        let mut factory = Vec::new();
        factory.push(0x6f); // PUSH16
        factory.extend_from_slice(&init);
        factory.extend_from_slice(&[0x5f, 0x52]); // at [16..32]
        // CREATE2(val=10, off=16, len=16, salt=0x55)
        push1(&mut factory, 0x55);
        push1(&mut factory, 16);
        push1(&mut factory, 16);
        push1(&mut factory, 10);
        factory.push(0xf5);
        push1(&mut factory, 32);
        factory.push(0x52);
        // Second CREATE2 with SAME salt -> collision -> returns 0!
        push1(&mut factory, 0x55);
        push1(&mut factory, 16);
        push1(&mut factory, 16);
        push1(&mut factory, 10);
        factory.push(0xf5);
        push1(&mut factory, 64);
        factory.push(0x52);
        push1(&mut factory, 64);
        push1(&mut factory, 32);
        factory.push(0xf3);
        m.insert(addr(0x42), mk_acct(1000, factory, 1, &[]));
        run_one(
            "nested_create2_and_collision",
            m,
            TxKind::Call(addr(0x42)),
            0,
            vec![],
            1_000_000,
            false,
        );
    }

    // 13. nested_create_then_parent_reverts: child creates & calls contract C, succeeds, then middle parent reverts!
    {
        let mut m = base_cache();
        let init = vec![
            0x67, 0x60, 0x42, 0x5f, 0x52, 0x60, 0x20, 0x5f, 0xf3, 0x5f, 0x52, 0x60, 8, 0x60, 24,
            0xf3,
        ];
        let mut creator = Vec::new();
        creator.push(0x6f);
        creator.extend_from_slice(&init);
        creator.extend_from_slice(&[0x5f, 0x52]);
        push1(&mut creator, 0x77);
        push1(&mut creator, 16);
        push1(&mut creator, 16);
        push1(&mut creator, 10);
        creator.push(0xf5);
        // Call the newly created contract to warm code_cache!
        push1(&mut creator, 32);
        creator.push(0x52);
        push1(&mut creator, 32);
        push1(&mut creator, 64);
        push1(&mut creator, 0);
        push1(&mut creator, 0);
        push1(&mut creator, 0);
        push1(&mut creator, 32);
        creator.push(0x51);
        creator.push(0x5a);
        creator.push(0xf1);
        creator.push(0x50);
        push1(&mut creator, 32);
        push1(&mut creator, 32);
        creator.push(0xf3); // return addr

        let mut mid = Vec::new();
        emit_call(&mut mid, 0x44, 0, 0, 0, 0, 32);
        mid.push(0x50);
        push1(&mut mid, 32);
        push1(&mut mid, 0);
        mid.push(0xfd); // REVERT with created addr!

        let mut root = Vec::new();
        emit_call(&mut root, 0x43, 0, 0, 0, 0, 32); // calls mid -> reverts!
        push1(&mut root, 32);
        root.push(0x52); // mem[32] = 0 (reverted)
        // Now call the reverted created addr (mem[0]) -> must have NO code (0 return len)!
        push1(&mut root, 32);
        push1(&mut root, 64);
        push1(&mut root, 0);
        push1(&mut root, 0);
        push1(&mut root, 0);
        push1(&mut root, 0);
        root.push(0x51);
        root.push(0x5a);
        root.push(0xf1);
        push1(&mut root, 96);
        root.push(0x52);
        // EXTCODESIZE of reverted created addr -> must be 0!
        push1(&mut root, 0);
        root.push(0x51);
        root.push(0x3b);
        push1(&mut root, 128);
        root.push(0x52);
        push1(&mut root, 160);
        push1(&mut root, 0);
        root.push(0xf3);

        m.insert(addr(0x42), mk_acct(1000, root, 1, &[]));
        m.insert(addr(0x43), mk_acct(1000, mid, 1, &[]));
        m.insert(addr(0x44), mk_acct(1000, creator, 1, &[]));
        run_one(
            "nested_create_then_parent_reverts",
            m,
            TxKind::Call(addr(0x42)),
            0,
            vec![],
            1_000_000,
            false,
        );
    }

    // 14. selfdestruct_same_tx_create: CREATE + SELFDESTRUCT to 0x777 -> wiped at end of tx!
    {
        let mut m = base_cache();
        // Initcode executes SELFDESTRUCT(0x777) immediately (same-tx created -> EIP-6780 wipes!)
        let init = vec![0x61, 0x07, 0x77, 0xff]; // PUSH2 0x0777 SELFDESTRUCT (4 bytes)
        let mut factory = Vec::new();
        factory.push(0x63);
        factory.extend_from_slice(&init);
        factory.extend_from_slice(&[0x5f, 0x52]); // at [28..32]
        push1(&mut factory, 4);
        push1(&mut factory, 28);
        push1(&mut factory, 200);
        factory.push(0xf0);
        push1(&mut factory, 0);
        factory.push(0x52);
        push1(&mut factory, 32);
        push1(&mut factory, 0);
        factory.push(0xf3);
        m.insert(addr(0x42), mk_acct(1000, factory, 1, &[]));
        m.insert(addr(0x777), mk_acct(10, vec![], 0, &[]));
        run_one(
            "selfdestruct_same_tx_create",
            m,
            TxKind::Call(addr(0x42)),
            0,
            vec![],
            1_000_000,
            false,
        );
    }

    // 15. selfdestruct_preexisting: EIP-6780 transfers balance but does NOT delete pre-existing contract!
    {
        let mut m = base_cache();
        let code = vec![0x61, 0x07, 0x77, 0xff];
        m.insert(addr(0x42), mk_acct(500, code, 1, &[(0, 42)]));
        m.insert(addr(0x777), mk_acct(10, vec![], 0, &[]));
        run_one(
            "selfdestruct_preexisting",
            m,
            TxKind::Call(addr(0x42)),
            0,
            vec![],
            1_000_000,
            false,
        );
    }

    // 16. selfdestruct_reverted_child: child creates + selfdestructs then reverts -> beneficiary untouched!
    {
        let mut m = base_cache();
        let init = vec![0x61, 0x07, 0x77, 0xff];
        let mut child = Vec::new();
        child.push(0x63);
        child.extend_from_slice(&init);
        child.extend_from_slice(&[0x5f, 0x52]);
        push1(&mut child, 4);
        push1(&mut child, 28);
        push1(&mut child, 200);
        child.push(0xf0);
        child.push(0x50);
        push1(&mut child, 0);
        push1(&mut child, 0);
        child.push(0xfd);
        let mut root = Vec::new();
        emit_call(&mut root, 0x43, 0, 0, 0, 0, 0);
        push1(&mut root, 0);
        root.push(0x52);
        push1(&mut root, 32);
        push1(&mut root, 0);
        root.push(0xf3);
        m.insert(addr(0x42), mk_acct(1000, root, 1, &[]));
        m.insert(addr(0x43), mk_acct(1000, child, 1, &[]));
        m.insert(addr(0x777), mk_acct(10, vec![], 0, &[]));
        run_one(
            "selfdestruct_reverted_child",
            m,
            TxKind::Call(addr(0x42)),
            0,
            vec![],
            1_000_000,
            false,
        );
    }

    // 17. delegatecall_semantics: tx sends value=100 -> 0x42 DELEGATECALLs 0x43 -> checks CALLER, CALLVALUE, ADDRESS, SSTORE
    {
        let mut m = base_cache();
        let lib = vec![
            0x34, 0x60, 0, 0x55, // SSTORE(0, CALLVALUE)
            0x33, 0x60, 1, 0x55, // SSTORE(1, CALLER)
            0x30, 0x60, 2, 0x55, // SSTORE(2, ADDRESS)
            0x34, 0x5f, 0x52, 0x60, 32, 0x5f, 0xf3,
        ];
        let mut root = Vec::new();
        push1(&mut root, 32);
        push1(&mut root, 0);
        push1(&mut root, 0);
        push1(&mut root, 0);
        push2(&mut root, 0x43);
        root.push(0x5a);
        root.push(0xf4); // DELEGATECALL
        push1(&mut root, 32);
        root.push(0x52);
        push1(&mut root, 64);
        push1(&mut root, 0);
        root.push(0xf3);
        m.insert(addr(0x42), mk_acct(1000, root, 1, &[]));
        m.insert(addr(0x43), mk_acct(50, lib, 1, &[]));
        run_one(
            "delegatecall_semantics",
            m,
            TxKind::Call(addr(0x42)),
            100,
            vec![],
            1_000_000,
            false,
        );
    }

    // 18. callcode_semantics: 0x42 CALLCODEs 0x43 with value=50
    {
        let mut m = base_cache();
        let lib = vec![
            0x34, 0x60, 0, 0x55, // SSTORE(0, CALLVALUE)
            0x33, 0x60, 1, 0x55, // SSTORE(1, CALLER)
            0x30, 0x60, 2, 0x55, // SSTORE(2, ADDRESS)
            0x00,
        ];
        let mut root = Vec::new();
        push1(&mut root, 0);
        push1(&mut root, 0);
        push1(&mut root, 0);
        push1(&mut root, 0);
        push1(&mut root, 50);
        push2(&mut root, 0x43);
        root.push(0x5a);
        root.push(0xf2); // CALLCODE
        push1(&mut root, 0);
        root.push(0x52);
        push1(&mut root, 32);
        push1(&mut root, 0);
        root.push(0xf3);
        m.insert(addr(0x42), mk_acct(1000, root, 1, &[]));
        m.insert(addr(0x43), mk_acct(50, lib, 1, &[]));
        run_one(
            "callcode_semantics",
            m,
            TxKind::Call(addr(0x42)),
            0,
            vec![],
            1_000_000,
            false,
        );
    }

    // 19. staticcall_violations: STATICCALL to SSTORE / LOG0 / value-CALL / CREATE / SELFDESTRUCT -> all must return 0!
    {
        let mut m = base_cache();
        let c_sstore = vec![0x60, 1, 0x5f, 0x55, 0x00];
        let c_log = vec![0x5f, 0x5f, 0xa0, 0x00];
        let mut c_val = Vec::new();
        emit_call(&mut c_val, 0x99, 1, 0, 0, 0, 0);
        c_val.push(0x00);
        let c_create = vec![0x5f, 0x5f, 0x5f, 0xf0, 0x00];
        let c_sd = vec![0x60, 0x99, 0xff];

        let mut root = Vec::new();
        for (idx, target) in [
            (0u8, 0x43u16),
            (32, 0x44),
            (64, 0x45),
            (96, 0x46),
            (128, 0x47),
        ] {
            push1(&mut root, 0);
            push1(&mut root, 0);
            push1(&mut root, 0);
            push1(&mut root, 0);
            push2(&mut root, target);
            push2(&mut root, 50_000);
            root.push(0xfa); // STATICCALL with fixed gas
            push1(&mut root, idx);
            root.push(0x52);
        }
        push1(&mut root, 160);
        push1(&mut root, 0);
        root.push(0xf3);
        m.insert(addr(0x42), mk_acct(1000, root, 1, &[]));
        m.insert(addr(0x43), mk_acct(100, c_sstore, 1, &[]));
        m.insert(addr(0x44), mk_acct(100, c_log, 1, &[]));
        m.insert(addr(0x45), mk_acct(100, c_val, 1, &[]));
        m.insert(addr(0x46), mk_acct(100, c_create, 1, &[]));
        m.insert(addr(0x47), mk_acct(100, c_sd, 1, &[]));
        run_one(
            "staticcall_violations",
            m,
            TxKind::Call(addr(0x42)),
            0,
            vec![],
            1_000_000,
            false,
        );
    }

    // 19b. callcode_insufficient_balance: CALLCODE with value > balance must return 0 & retain gas
    {
        let mut m = base_cache();
        let lib = vec![0x60, 99, 0x5f, 0x55, 0x00];
        let mut root = Vec::new();
        push1(&mut root, 0);
        push1(&mut root, 0);
        push1(&mut root, 0);
        push1(&mut root, 0);
        push2(&mut root, 5000);
        push2(&mut root, 0x43);
        push2(&mut root, 50_000);
        root.push(0xf2); // CALLCODE value=5000 > bal=100
        push1(&mut root, 0);
        root.push(0x52);
        push1(&mut root, 32);
        push1(&mut root, 0);
        root.push(0xf3);
        m.insert(addr(0x42), mk_acct(100, root, 1, &[]));
        m.insert(addr(0x43), mk_acct(50, lib, 1, &[]));
        run_one(
            "callcode_insufficient_balance",
            m,
            TxKind::Call(addr(0x42)),
            0,
            vec![],
            1_000_000,
            false,
        );
    }

    // 19c. selfdestruct_to_self_same_tx: EIP-6780 same-tx created contract selfdestructs to self -> burns balance to 0
    {
        let mut m = base_cache();
        let init = vec![0x30, 0xff]; // ADDRESS, SELFDESTRUCT
        let mut root = Vec::new();
        root.push(0x61);
        root.extend_from_slice(&init);
        root.extend_from_slice(&[0x5f, 0x52]);
        push1(&mut root, 2);
        push1(&mut root, 30);
        push1(&mut root, 250);
        root.push(0xf0); // CREATE with value=250
        push1(&mut root, 0);
        root.push(0x52);
        push1(&mut root, 32);
        push1(&mut root, 0);
        root.push(0xf3);
        m.insert(addr(0x42), mk_acct(1000, root, 1, &[]));
        run_one(
            "selfdestruct_to_self_same_tx",
            m,
            TxKind::Call(addr(0x42)),
            0,
            vec![],
            1_000_000,
            false,
        );
    }

    // 19d. selfdestruct_to_self_preexisting: EIP-6780 pre-existing contract selfdestructs to self -> keeps balance
    {
        let mut m = base_cache();
        let code = vec![0x30, 0xff]; // ADDRESS, SELFDESTRUCT
        m.insert(addr(0x42), mk_acct(500, code, 1, &[(0, 7)]));
        run_one(
            "selfdestruct_to_self_preexisting",
            m,
            TxKind::Call(addr(0x42)),
            0,
            vec![],
            1_000_000,
            false,
        );
    }

    // 19e. nested_eoa_calls_and_value: CALL EOA (0 val, +val, >bal), DELEGATECALL EOA, STATICCALL EOA, plus reverted child EOA value transfer
    {
        let mut m = base_cache();
        let mut child_rev = Vec::new();
        emit_call(&mut child_rev, 0x998, 77, 0, 0, 0, 0);
        child_rev.extend_from_slice(&[0x50, 0x5f, 0x5f, 0xfd]);
        let mut root = Vec::new();
        emit_call(&mut root, 0x990, 0, 0, 0, 0, 0);
        push1(&mut root, 0);
        root.push(0x52);
        emit_call(&mut root, 0x991, 25, 0, 0, 0, 0);
        push1(&mut root, 32);
        root.push(0x52);
        emit_call(&mut root, 0x992, 200, 0, 0, 0, 0);
        push1(&mut root, 64);
        root.push(0x52);
        push1(&mut root, 0);
        push1(&mut root, 0);
        push1(&mut root, 0);
        push1(&mut root, 0);
        push2(&mut root, 0x993);
        push2(&mut root, 50_000);
        root.push(0xf4); // DELEGATECALL EOA
        push1(&mut root, 96);
        root.push(0x52);
        push1(&mut root, 0);
        push1(&mut root, 0);
        push1(&mut root, 0);
        push1(&mut root, 0);
        push2(&mut root, 0x994);
        push2(&mut root, 50_000);
        root.push(0xfa); // STATICCALL EOA
        push1(&mut root, 128);
        root.push(0x52);
        emit_call(&mut root, 0x43, 0, 0, 0, 0, 0);
        push1(&mut root, 160);
        root.push(0x52);
        push1(&mut root, 192);
        push1(&mut root, 0);
        root.push(0xf3);
        m.insert(addr(0x42), mk_acct(100, root, 1, &[]));
        m.insert(addr(0x43), mk_acct(500, child_rev, 1, &[]));
        run_one(
            "nested_eoa_calls_and_value",
            m,
            TxKind::Call(addr(0x42)),
            0,
            vec![],
            1_000_000,
            false,
        );
    }

    // 20. precompiles_and_eoa: IDENTITY(0x04), SHA256(0x02), EOA with value, insufficient balance CALL
    {
        let mut m = base_cache();
        let mut root = Vec::new();
        // Store "hello" word in mem[0..32]
        push2(&mut root, 0xabcd);
        push1(&mut root, 0);
        root.push(0x52);
        // CALL IDENTITY(0x04) with value=10, in=[0..32], out=[32..64]
        emit_call(&mut root, 0x04, 10, 0, 32, 32, 32);
        push1(&mut root, 96);
        root.push(0x52);
        // CALL SHA256(0x02) with in=[0..32], out=[64..96]
        emit_call(&mut root, 0x02, 0, 0, 32, 64, 32);
        push1(&mut root, 128);
        root.push(0x52);
        // CALL EOA 0x999 with value=20
        emit_call(&mut root, 0x999, 20, 0, 0, 0, 0);
        push1(&mut root, 160);
        root.push(0x52);
        // CALL with insufficient balance (val=0xffff > 1000) -> returns 0, keeps gas!
        push1(&mut root, 0);
        push1(&mut root, 0);
        push1(&mut root, 0);
        push1(&mut root, 0);
        push2(&mut root, 0xffff);
        push2(&mut root, 0x999);
        root.push(0x5a);
        root.push(0xf1);
        push1(&mut root, 192);
        root.push(0x52);
        push1(&mut root, 224);
        push1(&mut root, 0);
        root.push(0xf3);
        m.insert(addr(0x42), mk_acct(1000, root, 1, &[]));
        run_one(
            "precompiles_and_eoa",
            m,
            TxKind::Call(addr(0x42)),
            0,
            vec![],
            1_000_000,
            false,
        );
    }

    // 21. env_extcode_logs_blockhash: exercises EXTCODE*, BALANCE, SELFBALANCE, BLOCKHASH, TX context, LOG2
    {
        let mut m = base_cache();
        let target_code = vec![0x60, 1, 0x60, 2, 0x01, 0x00];
        let mut root = Vec::new();
        push2(&mut root, 0x43);
        root.push(0x3b);
        push1(&mut root, 0);
        root.push(0x52); // EXTCODESIZE
        push2(&mut root, 0x43);
        root.push(0x3f);
        push1(&mut root, 32);
        root.push(0x52); // EXTCODEHASH
        push1(&mut root, 6);
        push1(&mut root, 0);
        push1(&mut root, 64);
        push2(&mut root, 0x43);
        root.push(0x3c); // EXTCODECOPY
        root.push(0x47);
        push1(&mut root, 96);
        root.push(0x52); // SELFBALANCE
        push2(&mut root, 499);
        root.push(0x40);
        push1(&mut root, 128);
        root.push(0x52); // BLOCKHASH(499)
        push2(&mut root, 100);
        root.push(0x40);
        push1(&mut root, 160);
        root.push(0x52); // BLOCKHASH(100) out of range -> 0
        root.push(0x32);
        root.push(0x3a);
        root.push(0x01); // ORIGIN + GASPRICE
        root.push(0x41);
        root.push(0x01); // + COINBASE
        root.push(0x42);
        root.push(0x01); // + TIMESTAMP
        root.push(0x43);
        root.push(0x01); // + NUMBER
        root.push(0x44);
        root.push(0x01); // + PREVRANDAO
        root.push(0x45);
        root.push(0x01); // + GASLIMIT
        root.push(0x46);
        root.push(0x01); // + CHAINID
        root.push(0x48);
        root.push(0x01); // + BASEFEE
        root.push(0x4a);
        root.push(0x01); // + BLOBBASEFEE
        root.push(0x5f);
        root.push(0x49);
        root.push(0x01); // + BLOBHASH(0)
        push1(&mut root, 192);
        root.push(0x52);
        // LOG2(off=0, size=64, topic1=0xaa, topic2=0xbb)
        push1(&mut root, 0xbb);
        push1(&mut root, 0xaa);
        push1(&mut root, 64);
        push1(&mut root, 0);
        root.push(0xa2);
        push1(&mut root, 224);
        push1(&mut root, 0);
        root.push(0xf3);
        m.insert(addr(0x42), mk_acct(777, root, 1, &[]));
        m.insert(addr(0x43), mk_acct(888, target_code, 1, &[]));
        run_one(
            "env_extcode_logs_blockhash",
            m,
            TxKind::Call(addr(0x42)),
            0,
            vec![],
            1_000_000,
            false,
        );
    }

    // 22. stateless_backup_and_access_list: runs stateless_execute() (BackupHook -> preserve_top_level_backup=true)
    //     on nested storage + value transfer + CREATE -> checks full DB undo & make_access_list() parity!
    {
        let mut m = base_cache();
        let child = vec![
            0x5f, 0x54, 0x60, 1, 0x01, 0x5f, 0x55, 0x60, 2, 0x54, 0x50, 0x00,
        ];
        let mut root = Vec::new();
        push1(&mut root, 9);
        push1(&mut root, 1);
        root.push(0x55);
        emit_call(&mut root, 0x43, 33, 0, 0, 0, 0);
        push1(&mut root, 0);
        root.push(0x52);
        push1(&mut root, 32);
        push1(&mut root, 0);
        root.push(0xf3);
        m.insert(addr(0x42), mk_acct(1000, root, 1, &[(1, 4)]));
        m.insert(addr(0x43), mk_acct(100, child, 1, &[(0, 7), (2, 11)]));
        run_one(
            "stateless_backup_and_access_list",
            m,
            TxKind::Call(addr(0x42)),
            0,
            vec![],
            1_000_000,
            true,
        );
    }

    // 23. eip7702_delegated_call: delegated call to contract (0x44 -> 0x45) AND delegated call to precompile (0x46 -> 0x04)
    {
        let mut m = base_cache();
        let mut del_contract = vec![0xef, 0x01, 0x00];
        del_contract.extend_from_slice(addr(0x45).as_bytes());
        let mut del_precompile = vec![0xef, 0x01, 0x00];
        del_precompile.extend_from_slice(addr(0x04).as_bytes());
        // 0x45 increments slot 0 of ADDRESS (0x44!) and returns 0x99
        let impl_code = vec![
            0x5f, 0x54, 0x60, 1, 0x01, 0x5f, 0x55, 0x60, 0x99, 0x5f, 0x52, 0x60, 32, 0x5f, 0xf3,
        ];
        let mut root = Vec::new();
        push1(&mut root, 0xaa);
        push1(&mut root, 0);
        root.push(0x52);
        emit_call(&mut root, 0x44, 0, 0, 32, 32, 32); // delegated -> 0x45
        push1(&mut root, 64);
        root.push(0x52);
        emit_call(&mut root, 0x46, 0, 0, 32, 96, 32); // delegated -> 0x04 (must NOT run identity precompile!)
        push1(&mut root, 128);
        root.push(0x52);
        push1(&mut root, 160);
        push1(&mut root, 0);
        root.push(0xf3);
        m.insert(addr(0x42), mk_acct(1000, root, 1, &[]));
        m.insert(addr(0x44), mk_acct(0, del_contract, 1, &[(0, 10)]));
        m.insert(addr(0x45), mk_acct(0, impl_code, 1, &[]));
        m.insert(addr(0x46), mk_acct(0, del_precompile, 1, &[]));
        run_one(
            "eip7702_delegated_call",
            m,
            TxKind::Call(addr(0x42)),
            0,
            vec![],
            1_000_000,
            false,
        );
    }
}

fn bench_case(
    name: &str,
    runs: u64,
    cache: FxHashMap<Address, Account>,
    to: Address,
    calldata: Vec<u8>,
    check_addr: Address,
    check_slot: H256,
) {
    let sender = addr(0x1000);
    let mut db = GeneralizedDatabase::new_with_account_state(Arc::new(MockStore), cache);
    let (mut stacks, mut memories, mut initcodes) = (vec![], vec![], vec![]);
    let data = Bytes::from(calldata);
    let mut gas = 0u64;
    let mut refund = 0u64;
    let mut out = Bytes::new();
    let mut log_cnt = 0usize;
    let start = Instant::now();
    for nonce in 0..runs {
        let tx = Transaction::EIP1559Transaction(EIP1559Transaction {
            to: TxKind::Call(to),
            data: data.clone(),
            gas_limit: 5_000_000,
            nonce,
            chain_id: 1,
            ..Default::default()
        });
        let env = mk_env(sender, nonce, 5_000_000);
        let mut vm = VM::new_pooled(
            env,
            &mut db,
            &tx,
            LevmCallTracer::disabled(),
            VMType::L1,
            &NativeCrypto,
            None,
            &mut stacks,
            &mut memories,
            &mut initcodes,
        )
        .unwrap();
        let r = vm.execute().unwrap();
        assert!(r.is_success(), "{name}: {:?}", r.result);
        gas += r.gas_used;
        refund += r.gas_refunded;
        log_cnt += r.logs.len();
        out = r.output;
        vm.reclaim_into(&mut stacks, &mut memories, &mut initcodes);
    }
    let elapsed = start.elapsed().as_nanos();
    let value = db.current_accounts_state[&check_addr]
        .storage
        .get(&check_slot)
        .copied()
        .unwrap_or_default();
    println!("BENCH {name} {elapsed} {gas} {refund} {log_cnt} {value} {out:x}");
}

fn run_realistic_benches(runs: u64) {
    let sender = addr(0x1000);
    let mk_base = || {
        let mut m = FxHashMap::default();
        m.insert(sender, mk_acct(10_000_000_000_000_000_000, vec![], 0, &[]));
        m
    };

    // 1. erc20_transfer: read calldata (to, amount), SLOAD bal[from] & bal[to], sub/add, 2x SSTORE, LOG3, return 1
    {
        let mut c = Vec::new();
        // key_from = CALLER (slot = keccak(caller, 0))
        c.extend_from_slice(&[0x33, 0x5f, 0x52, 0x5f, 0x60, 32, 0x52, 0x60, 64, 0x5f, 0x20]); // [k_from]
        // bal_from = SLOAD(k_from)
        c.extend_from_slice(&[0x80, 0x54]); // [bal_from, k_from]
        // amount = CALLDATALOAD(32)
        c.extend_from_slice(&[0x60, 32, 0x35]); // [amt, bal_from, k_from]
        // bal_from - amt -> SSTORE(k_from, new_from)
        c.extend_from_slice(&[0x80, 0x91, 0x03, 0x90, 0x91, 0x55]); // stack: [amt]
        // key_to = keccak(calldataload(0), 0)
        c.extend_from_slice(&[
            0x5f, 0x35, 0x5f, 0x52, 0x5f, 0x60, 32, 0x52, 0x60, 64, 0x5f, 0x20,
        ]); // [k_to, amt]
        c.extend_from_slice(&[0x80, 0x54, 0x82, 0x01, 0x90, 0x55]); // SSTORE(k_to, bal_to + amt); stack: [amt]
        // LOG3(mem[0..32]=amt, topic0=0xdd, topic1=caller, topic2=to)
        c.extend_from_slice(&[
            0x5f, 0x52, 0x5f, 0x35, 0x33, 0x60, 0xdd, 0x60, 32, 0x5f, 0xa3,
        ]);
        c.extend_from_slice(&[0x60, 1, 0x5f, 0x52, 0x60, 32, 0x5f, 0xf3]);

        // Pre-fund sender's ERC-20 slot so subtraction never underflows!
        let mut buf = [0u8; 64];
        buf[12..32].copy_from_slice(sender.as_bytes());
        let k_from = H256(ethrex_crypto::keccak::keccak_hash(&buf));
        let mut st = FxHashMap::default();
        st.insert(k_from, U256::from(1_000_000_000u64));
        let mut m = mk_base();
        m.insert(
            addr(0x110),
            Account::new(
                U256::zero(),
                Code::from_bytecode(Bytes::from(c), &NativeCrypto),
                1,
                st,
            ),
        );
        let mut cd = vec![0u8; 64];
        cd[31] = 0x99; // recipient 0x99
        cd[63] = 1; // amount = 1
        let mut buf_to = [0u8; 64];
        buf_to[31] = 0x99;
        let k_to = H256(ethrex_crypto::keccak::keccak_hash(&buf_to));
        bench_case(
            "erc20_transfer",
            runs,
            m,
            addr(0x110),
            cd,
            addr(0x110),
            k_to,
        );
    }

    // 2. dex_swap: Router(0x20) -> Pair(0x21) -> TokenA(0x22) + TokenB(0x23) + Pair reserves update + TokenA fee call (repeated!)
    {
        // Token contract: increments slot[calldataload(0)] by 1, decrements slot[calldataload(32)] by 1, emits LOG2, returns 1
        let mut tok = Vec::new();
        tok.extend_from_slice(&[0x5f, 0x35, 0x80, 0x54, 0x60, 1, 0x01, 0x90, 0x55]);
        tok.extend_from_slice(&[0x60, 32, 0x35, 0x80, 0x54, 0x60, 1, 0x90, 0x03, 0x90, 0x55]);
        tok.extend_from_slice(&[0x60, 1, 0x5f, 0x52, 0x60, 0xaa, 0x33, 0x60, 32, 0x5f, 0xa2]);
        tok.extend_from_slice(&[0x60, 1, 0x5f, 0x52, 0x60, 32, 0x5f, 0xf3]);

        // Pair contract: reads reserve0(0), reserve1(1), calls TokenA(0x22), calls TokenB(0x23), calls TokenA(0x22) again (fee), updates reserves, emits LOG1, returns reserves
        let mut pair = Vec::new();
        pair.extend_from_slice(&[0x5f, 0x54, 0x60, 1, 0x54]); // [r1, r0]
        // calldata for token: slot 0 (+1), slot 1 (-1)
        pair.extend_from_slice(&[0x5f, 0x5f, 0x52, 0x60, 1, 0x60, 32, 0x52]);
        emit_call(&mut pair, 0x22, 0, 0, 64, 64, 32);
        pair.push(0x50);
        emit_call(&mut pair, 0x23, 0, 0, 64, 64, 32);
        pair.push(0x50);
        emit_call(&mut pair, 0x22, 0, 0, 64, 64, 32);
        pair.push(0x50); // repeated call to TokenA!
        // update r1 -= 1, r0 += 1
        pair.extend_from_slice(&[0x60, 1, 0x90, 0x03, 0x80, 0x60, 1, 0x55]); // r1' stored at slot 1
        pair.extend_from_slice(&[0x90, 0x60, 1, 0x01, 0x80, 0x5f, 0x55]); // r0' stored at slot 0
        pair.extend_from_slice(&[0x5f, 0x52, 0x60, 32, 0x52]);
        pair.extend_from_slice(&[0x60, 0xbb, 0x60, 64, 0x5f, 0xa1]); // LOG1
        pair.extend_from_slice(&[0x60, 64, 0x5f, 0xf3]);

        // Router: calls Pair(0x21), returns output
        let mut router = Vec::new();
        emit_call(&mut router, 0x21, 0, 0, 0, 0, 64);
        router.extend_from_slice(&[0x50, 0x60, 64, 0x5f, 0xf3]);

        let mut m = mk_base();
        m.insert(addr(0x20), mk_acct(0, router, 1, &[]));
        m.insert(
            addr(0x21),
            mk_acct(0, pair, 1, &[(0, 1_000_000), (1, 1_000_000)]),
        );
        m.insert(
            addr(0x22),
            mk_acct(0, tok.clone(), 1, &[(0, 1_000_000), (1, 1_000_000)]),
        );
        m.insert(
            addr(0x23),
            mk_acct(0, tok, 1, &[(0, 1_000_000), (1, 1_000_000)]),
        );
        bench_case("dex_swap", runs, m, addr(0x20), vec![], addr(0x21), slot(0));
    }

    // 3. multicall_8: dispatcher makes 8 subcalls cycling across 3 contracts (exercises code_cache + flat journal!)
    {
        let worker = vec![
            0x5f, 0x54, 0x60, 1, 0x01, 0x80, 0x5f, 0x55, 0x5f, 0x52, 0x60, 32, 0x5f, 0xf3,
        ];
        let mut disp = Vec::new();
        for i in 0u16..8 {
            emit_call(&mut disp, 0x31 + (i % 3), 0, 0, 0, 0, 32);
            disp.push(0x50);
        }
        disp.extend_from_slice(&[0x60, 32, 0x5f, 0xf3]);
        let mut m = mk_base();
        m.insert(addr(0x30), mk_acct(0, disp, 1, &[]));
        for i in 0u64..3 {
            m.insert(addr(0x31 + i), mk_acct(0, worker.clone(), 1, &[]));
        }
        bench_case(
            "multicall_8",
            runs,
            m,
            addr(0x30),
            vec![],
            addr(0x31),
            slot(0),
        );
    }

    // 4. nested8_4slots: depth 8 where leaf updates 4 storage slots
    {
        let mut leaf = Vec::new();
        for s in 0u8..4 {
            push1(&mut leaf, s);
            leaf.push(0x54);
            push1(&mut leaf, 1);
            leaf.push(0x01);
            push1(&mut leaf, s);
            leaf.push(0x55);
        }
        leaf.extend_from_slice(&[0x5f, 0x54, 0x5f, 0x52, 0x60, 32, 0x5f, 0xf3]);
        let mut m = mk_base();
        for i in 0u16..8 {
            let mut relay = Vec::new();
            emit_call(&mut relay, 0x51 + i, 0, 0, 0, 0, 32);
            relay.extend_from_slice(&[0x50, 0x60, 32, 0x5f, 0xf3]);
            m.insert(addr(0x50 + u64::from(i)), mk_acct(0, relay, 1, &[]));
        }
        m.insert(addr(0x58), mk_acct(0, leaf, 1, &[]));
        bench_case(
            "nested8_4slots",
            runs,
            m,
            addr(0x50),
            vec![],
            addr(0x58),
            slot(0),
        );
    }

    // 5. nested8_each_rw: depth 8 where EVERY level (0..8) does SLOAD+SSTORE before calling next level!
    {
        let leaf = vec![
            0x5f, 0x54, 0x60, 1, 0x01, 0x80, 0x5f, 0x55, 0x5f, 0x52, 0x60, 32, 0x5f, 0xf3,
        ];
        let mut m = mk_base();
        for i in 0u16..8 {
            let mut relay = vec![0x5f, 0x54, 0x60, 1, 0x01, 0x5f, 0x55];
            emit_call(&mut relay, 0x61 + i, 0, 0, 0, 0, 32);
            relay.extend_from_slice(&[0x50, 0x60, 32, 0x5f, 0xf3]);
            m.insert(addr(0x60 + u64::from(i)), mk_acct(0, relay, 1, &[]));
        }
        m.insert(addr(0x68), mk_acct(0, leaf, 1, &[]));
        bench_case(
            "nested8_each_rw",
            runs,
            m,
            addr(0x60),
            vec![],
            addr(0x68),
            slot(0),
        );
    }

    // 6. compute_storage_jit: >=520B bytecode with 200-iter arithmetic loop + SLOAD/SSTORE (triggers Tier 2 JIT!)
    {
        let mut c = Vec::new();
        c.extend_from_slice(&[0x5f, 0x54]); // acc = SLOAD(0)
        push2(&mut c, 200); // counter = 200
        let lp = c.len() as u16;
        c.extend_from_slice(&[0x5b, 0x90, 0x60, 3, 0x01, 0x90, 0x60, 1, 0x90, 0x03, 0x80]);
        push2(&mut c, lp);
        c.extend_from_slice(&[0x57, 0x50]); // loop until counter==0, pop counter
        for _ in 0..170 {
            c.extend_from_slice(&[0x60, 1, 0x01]);
        }
        c.extend_from_slice(&[0x80, 0x5f, 0x55, 0x5f, 0x52, 0x60, 32, 0x5f, 0xf3]);
        assert!(c.len() >= 520);
        let mut m = mk_base();
        m.insert(addr(0x70), mk_acct(0, c, 1, &[]));
        bench_case(
            "compute_storage_jit",
            runs,
            m,
            addr(0x70),
            vec![],
            addr(0x70),
            slot(0),
        );
    }

    // 7. precompile_and_state: SHA256(0x02) + IDENTITY(0x04) + SSTORE
    {
        let mut c = Vec::new();
        c.extend_from_slice(&[0x5f, 0x54, 0x5f, 0x52]); // mem[0..32] = SLOAD(0)
        emit_call(&mut c, 0x02, 0, 0, 32, 32, 32);
        c.push(0x50); // SHA256 -> mem[32..64]
        emit_call(&mut c, 0x04, 0, 32, 32, 64, 32);
        c.push(0x50); // IDENTITY -> mem[64..96]
        c.extend_from_slice(&[
            0x60, 64, 0x51, 0x80, 0x5f, 0x55, 0x5f, 0x52, 0x60, 32, 0x5f, 0xf3,
        ]);
        let mut m = mk_base();
        m.insert(addr(0x80), mk_acct(0, c, 1, &[(0, 1)]));
        bench_case(
            "precompile_and_state",
            runs,
            m,
            addr(0x80),
            vec![],
            addr(0x80),
            slot(0),
        );
    }
}

fn run_journal_suite() {
    // Revisit the same slots twice, changing and restoring each original
    // value. Try a successful child and a reverting child under each of
    // parent success, parent revert and stateless execution.
    for width in [1u16, 4, 7, 8, 9, 16, 31, 32, 33, 63, 64, 65, 128] {
        for mode in 0..6 {
            let mut m = FxHashMap::default();
            m.insert(
                addr(0x1000),
                mk_acct(10_000_000_000_000_000_000, vec![], 0, &[]),
            );
            let mut code = Vec::new();
            let mut st = vec![];
            for j in 0..width {
                st.push((u64::from(j), u64::from(j) + 10));
                push1(&mut code, if j % 2 == 0 { 0 } else { 5 });
                push2(&mut code, j);
                code.push(0x55);
            }
            for j in (0..width).rev() {
                push2(&mut code, j);
                code.extend_from_slice(&[0x54, 0x50]);
                push2(&mut code, j + 10);
                push2(&mut code, j);
                code.push(0x55);
            }
            let mut parent = Vec::new();
            if mode >= 3 {
                code.extend_from_slice(&[0x60, 0, 0x60, 0, 0xfd]);
            } else {
                code.push(0);
            }
            for _ in 0..2 {
                emit_call(&mut parent, 0x43, 1, 0, 0, 0, 0);
                parent.push(0x50);
            }
            if mode % 3 == 1 {
                parent.extend_from_slice(&[0x60, 0, 0x60, 0, 0xfd]);
            } else {
                parent.push(0);
            }
            m.insert(addr(0x42), mk_acct(5000, parent, 1, &[]));
            m.insert(addr(0x43), mk_acct(5000, code, 1, &st));
            run_one(
                &format!("slots_{width}_{mode}"),
                m,
                TxKind::Call(addr(0x42)),
                0,
                vec![],
                15_000_000,
                mode % 3 == 2,
            );
        }
    }
    // Cross the inline account and code-cache capacities. Touch children
    // first in ascending order with value, then in reverse order without.
    for width in [1u16, 4, 8, 16, 32, 33, 64, 96] {
        for mode in 0..3 {
            let mut m = FxHashMap::default();
            m.insert(
                addr(0x1000),
                mk_acct(10_000_000_000_000_000_000, vec![], 0, &[]),
            );
            let mut parent = Vec::new();
            for j in 0..width {
                let mut child = vec![0x60, u8::try_from(j + 1).unwrap(), 0x60, 0, 0x55];
                if j % 3 == 0 {
                    child.extend_from_slice(&[0x60, 0, 0x60, 0, 0xfd]);
                } else {
                    child.push(0);
                }
                m.insert(
                    addr(u64::from(j + 0x100)),
                    mk_acct(100, child, 1, &[(0, 42)]),
                );
                emit_call(&mut parent, j + 0x100, 2, 0, 0, 0, 0);
                parent.push(0x50);
            }
            for j in (0..width).rev() {
                emit_call(&mut parent, j + 0x100, 0, 0, 0, 0, 0);
                parent.push(0x50);
            }
            if mode == 1 {
                parent.extend_from_slice(&[0x60, 0, 0x60, 0, 0xfd]);
            } else {
                parent.push(0);
            }
            m.insert(addr(0x42), mk_acct(5000, parent, 1, &[]));
            run_one(
                &format!("accounts_{width}_{mode}"),
                m,
                TxKind::Call(addr(0x42)),
                0,
                vec![],
                15_000_000,
                mode == 2,
            );
        }
    }
}

fn main() {
    let args: Vec<String> = std::env::args().collect();
    match args.get(1).map(|s| s.as_str()) {
        Some("parity") => run_parity_suite(),
        Some("journal") => run_journal_suite(),
        Some("bench") => {
            let runs: u64 = args.get(2).unwrap().parse().unwrap();
            run_realistic_benches(runs);
        }
        _ => panic!("usage: parity | journal | bench <N>"),
    }
}
