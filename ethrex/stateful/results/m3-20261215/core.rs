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
use std::{sync::Arc, time::Instant};

struct Empty;
impl Database for Empty {
    fn get_account_state(&self, _: Address) -> Result<AccountState, DatabaseError> {
        Ok(AccountState::default())
    }
    fn get_storage_value(&self, _: Address, _: H256) -> Result<U256, DatabaseError> {
        Ok(U256::zero())
    }
    fn get_block_hash(&self, _: u64) -> Result<H256, DatabaseError> {
        Ok(H256::zero())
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

fn main() {
    let runs: u64 = std::env::args().nth(1).unwrap().parse().unwrap();
    assert!(runs > 0);
    let sender = Address::from_low_u64_be(0x100);
    let root = Address::from_low_u64_be(0x42);
    let ret = vec![0x60, 42, 0x5f, 0x52, 0x60, 32, 0x5f, 0xf3];
    let storage = vec![
        0x5f, 0x54, 0x60, 1, 0x01, 0x80, 0x5f, 0x55, 0x5f, 0x52, 0x60, 32, 0x5f, 0xf3,
    ];
    let revert = vec![0x60, 1, 0x5f, 0x55, 0x5f, 0x5f, 0xfd];
    let mut large = ret.clone();
    large.resize(16384, 0);
    for (name, depth, leaf) in [
        ("return", 0, ret),
        ("large", 0, large),
        ("write", 0, storage.clone()),
        ("revert", 0, revert.clone()),
        ("nested", 4, storage.clone()),
        ("deep", 8, storage),
        ("caught", 4, revert),
    ] {
        let mut cache = FxHashMap::default();
        let account = |code: Vec<u8>| {
            Account::new(
                U256::from(1000000000000000000u64),
                Code::from_bytecode(Bytes::from(code), &NativeCrypto),
                0,
                FxHashMap::default(),
            )
        };
        cache.insert(sender, account(vec![]));
        for i in 0..depth {
            // CALL the next account, returning the success flag and its output.
            let code = vec![
                0x60,
                32,
                0x60,
                32,
                0x5f,
                0x5f,
                0x5f,
                0x60,
                0x43 + i,
                0x5a,
                0xf1,
                0x5f,
                0x52,
                0x60,
                64,
                0x5f,
                0xf3,
            ];
            cache.insert(Address::from_low_u64_be(0x42 + u64::from(i)), account(code));
        }
        let last = Address::from_low_u64_be(0x42 + u64::from(depth));
        cache.insert(last, account(leaf));
        let mut db = GeneralizedDatabase::new_with_account_state(Arc::new(Empty), cache);
        let (mut stacks, mut memories, mut initcodes) = (vec![], vec![], vec![]);
        let mut gas = 0u64;
        let mut refund = 0u64;
        let mut out = Bytes::new();
        let start = Instant::now();
        for nonce in 0..runs {
            let tx = Transaction::EIP1559Transaction(EIP1559Transaction {
                to: TxKind::Call(root),
                gas_limit: 1_000_000,
                nonce,
                chain_id: 1,
                ..Default::default()
            });
            let fork = Fork::BPO2;
            let env = Environment {
                origin: sender,
                chain_id: U256::one(),
                tx_nonce: nonce,
                gas_limit: 1_000_000,
                block_gas_limit: 60_000_000,
                config: EVMConfig::new(fork, EVMConfig::canonical_values(fork)),
                ..Default::default()
            };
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
            assert_eq!(r.is_success(), name != "revert", "{name}: {:?}", r.result);
            gas += r.gas_used;
            refund += r.gas_refunded;
            out = r.output;
            vm.reclaim_into(&mut stacks, &mut memories, &mut initcodes);
        }
        let elapsed = start.elapsed().as_nanos();
        let value = db.current_accounts_state[&last]
            .storage
            .get(&H256::zero())
            .copied()
            .unwrap_or_default();
        let expected = if matches!(name, "write" | "nested" | "deep") {
            runs
        } else {
            0
        };
        assert_eq!(value, U256::from(expected), "{name}");
        println!("{name} {elapsed} {gas} {refund} {value} {out:x}");
    }
}
