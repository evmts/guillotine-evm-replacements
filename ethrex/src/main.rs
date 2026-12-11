mod native;

use bytes::Bytes;
use ethrex_common::{
    Address, H256, U256,
    types::{
        Account, AccountState, ChainConfig, Code, CodeMetadata, Fork, LegacyTransaction,
        Transaction, TxKind,
    },
};
use ethrex_crypto::NativeCrypto;
use ethrex_levm::{
    Environment,
    call_frame::CallFrame,
    db::{Database, gen_db::GeneralizedDatabase},
    environment::EVMConfig,
    errors::{DatabaseError, TxResult},
    tracing::LevmCallTracer,
    vm::{ExternalFrameRunner, VM, VMType},
};
use native::Native;
use rustc_hash::FxHashMap;
use serde::Deserialize;
use std::{sync::Arc, time::Instant};

const CALLER: [u8; 20] = [
    0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0xa0,
];
const CONTRACT: [u8; 20] = [
    0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0x10, 0x10,
];
const WARMUP: usize = 500;
const CALLS: usize = 1000;
const ROUNDS: usize = 12;

struct EmptyStore;
impl Database for EmptyStore {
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
        Ok(ChainConfig {
            chain_id: 1,
            ..Default::default()
        })
    }
    fn get_account_code(&self, _: H256) -> Result<Code, DatabaseError> {
        Ok(Code::default())
    }
    fn get_code_metadata(&self, _: H256) -> Result<CodeMetadata, DatabaseError> {
        Ok(CodeMetadata { length: 0 })
    }
}

#[derive(Deserialize)]
struct Fixture {
    calldata: String,
    gas_limit: u64,
    workloads: Vec<Workload>,
}

#[derive(Deserialize)]
struct Workload {
    name: String,
    code: String,
    gas_used: u64,
    output: String,
}

struct Case {
    code: Vec<u8>,
    gas_used: u64,
    output: Vec<u8>,
}

type Outcome = (u64, u64, U256, u64);

fn run(
    tx: &Transaction,
    env: &Environment,
    cache: &FxHashMap<Address, Account>,
    fixture: &Case,
    native: Option<&mut Native>,
) -> Result<Outcome, Box<dyn std::error::Error>> {
    let mut db = GeneralizedDatabase::new_with_account_state(Arc::new(EmptyStore), cache.clone());
    let mut callback = native.map(|engine| {
        move |frame: &CallFrame| engine.run(frame, &fixture.code, fixture.gas_used, &fixture.output)
    });
    let report = {
        let mut vm = VM::new(
            env.clone(),
            &mut db,
            tx,
            LevmCallTracer::disabled(),
            VMType::L1,
            &NativeCrypto,
            None,
        )?;
        vm.external_frame_runner = callback
            .as_mut()
            .map(|run| run as &mut ExternalFrameRunner<'_>);
        vm.execute()?
    };
    if !matches!(report.result, TxResult::Success)
        || report.output.as_ref() != fixture.output
        || !report.logs.is_empty()
    {
        return Err("unexpected LEVM transaction result".into());
    }
    let sender = db.get_account(Address::from(CALLER))?;
    Ok((
        report.gas_used,
        report.gas_spent,
        sender.info.balance,
        sender.info.nonce,
    ))
}

fn main() -> Result<(), Box<dyn std::error::Error>> {
    Native::init();
    let fixture: Fixture = serde_json::from_str(include_str!("../../fixtures/osaka.json"))?;
    let check_only = std::env::args().any(|arg| arg == "--check");
    let caller = Address::from(CALLER);
    let contract = Address::from(CONTRACT);
    let tx = Transaction::LegacyTransaction(LegacyTransaction {
        gas: fixture.gas_limit,
        to: TxKind::Call(contract),
        data: Bytes::from(hex::decode(fixture.calldata)?),
        ..Default::default()
    });
    let env = Environment {
        origin: caller,
        gas_limit: fixture.gas_limit,
        config: EVMConfig::new(Fork::Osaka, Default::default()),
        block_gas_limit: 30_000_000,
        prev_randao: Some(H256::zero()),
        chain_id: U256::from(1),
        ..Default::default()
    };
    let labels = ["levm", "guillotine-tier1", "guillotine-tier2"];
    println!("workload,engine,round,calls,ns_per_call,gas_used,gas_spent");
    for workload in fixture
        .workloads
        .into_iter()
        .filter(|workload| workload.name != "add-one")
    {
        let case = Case {
            code: hex::decode(workload.code)?,
            gas_used: workload.gas_used,
            output: hex::decode(workload.output)?,
        };
        let mut cache = FxHashMap::default();
        cache.insert(
            caller,
            Account::new(
                U256::from(1_000_000),
                Code::default(),
                0,
                FxHashMap::default(),
            ),
        );
        cache.insert(
            contract,
            Account::new(
                U256::zero(),
                Code::from_bytecode(Bytes::copy_from_slice(&case.code), &NativeCrypto),
                1,
                FxHashMap::default(),
            ),
        );
        let mut engines = [
            None,
            Some(Native::new(&case.code, false)?),
            Some(Native::new(&case.code, true)?),
        ];
        let expected = run(&tx, &env, &cache, &case, None)?;
        assert_eq!(expected.3, 1, "caller nonce must advance exactly once");
        for engine in &mut engines {
            for _ in 0..if check_only { 4 } else { WARMUP } {
                assert_eq!(run(&tx, &env, &cache, &case, engine.as_mut())?, expected);
            }
        }
        if !check_only {
            for round in 0..ROUNDS {
                for offset in 0..engines.len() {
                    let index = (round + offset) % engines.len();
                    let start = Instant::now();
                    for _ in 0..CALLS {
                        assert_eq!(
                            run(&tx, &env, &cache, &case, engines[index].as_mut())?,
                            expected
                        );
                    }
                    let ns = start.elapsed().as_nanos() as f64 / CALLS as f64;
                    println!(
                        "{},{},{},{CALLS},{ns:.3},{},{}",
                        workload.name,
                        labels[index],
                        round + 1,
                        expected.0,
                        expected.1
                    );
                }
            }
        }
        assert!(engines[2].as_ref().is_some_and(Native::verify_jit));
        eprintln!(
            "{}: parity verified, gas used {}, gas charged {}, caller nonce {}",
            workload.name, expected.0, expected.1, expected.3
        );
    }
    Ok(())
}
