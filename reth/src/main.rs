mod native;

use alloy_primitives::{Address, Bytes};
use evm2::{
    BaseEvmTypes, Evm, ExecutionConfig, ExecutionError, SpecId, TxResult,
    bytecode::Bytecode,
    env::BlockEnv,
    evm::{InMemoryDB, InterpreterRunner, registry::TxRegistry},
    interpreter::{Host, InstrStop, Interpreter, Message},
};
use native::{FRAME_GAS, Native, PROGRAM, supports_frame};
use reth_chainspec::MAINNET;
use reth_evm::ConfigureEvm;
use reth_evm_ethereum::{EthEvmConfig, EthEvmEnv, EvmFactory};
use std::{
    hint::black_box,
    path::Path,
    sync::{Arc, Mutex, atomic::{AtomicU64, Ordering}},
    time::Instant,
};

const INPUT_GAS: u64 = 1_000_000;
const SAMPLES: usize = 11;
const CALLS: usize = 50_000;
const WARMUP: usize = 4_000;

struct Runner {
    native: Mutex<Native>,
    frames: AtomicU64,
}

impl std::fmt::Debug for Runner {
    fn fmt(&self, f: &mut std::fmt::Formatter<'_>) -> std::fmt::Result {
        f.write_str("Guillotine compute runner")
    }
}

impl InterpreterRunner<BaseEvmTypes> for Runner {
    fn supports(&self, config: &ExecutionConfig<BaseEvmTypes>) -> bool {
        config.base_spec_id() == SpecId::OSAKA && config.version().memory_limit >= 32
    }

    fn run<'frame, 'host>(
        &self,
        interpreter: &mut Interpreter<'frame, 'host, BaseEvmTypes>,
        _host: &mut Evm<'host, BaseEvmTypes>,
    ) -> Option<InstrStop> {
        let gas = interpreter.gas().remaining();
        if !supports_frame(interpreter.original_bytecode_slice(), interpreter.input(), gas) {
            return None;
        }
        let result = self
            .native
            .lock()
            .map_err(|error| error.to_string())
            .and_then(|mut native| native.execute(interpreter.input(), gas));
        let (output, gas_left) = match result {
            Ok(result) => result,
            Err(error) => return Some(interpreter.fail(ExecutionError::Fatal(error.into()))),
        };
        if let Err(stop) = interpreter.memory_mut().resize(0, output.len()) {
            return Some(stop);
        }
        interpreter.memory_mut().set(0, &output);
        interpreter.set_output(0..32);
        interpreter.gas_mut().set_remaining(gas_left);
        self.frames.fetch_add(1, Ordering::Relaxed);
        Some(InstrStop::Return)
    }
}

#[derive(Clone, Debug)]
struct Factory(Option<Arc<Runner>>);

impl EvmFactory for Factory {
    type Types = BaseEvmTypes;
    type SpecId = SpecId;

    fn spec_id(&self, spec: SpecId) -> SpecId {
        spec
    }

    fn tx_registry(&self, spec: SpecId) -> TxRegistry<Self::Types, TxResult<Self::Types>> {
        evm2::ethereum::ethereum_tx_registry(spec)
    }

    fn configure_evm(&self, evm: &mut Evm<'_, BaseEvmTypes>) {
        if let Some(runner) = &self.0 {
            evm.set_shared_interpreter_runner(runner.clone());
        }
    }
}

fn sample(
    evm: &mut Evm<'_, BaseEvmTypes>,
    message: &mut Message,
    calls: usize,
) -> Result<f64, ExecutionError> {
    let start = Instant::now();
    for _ in 0..calls {
        black_box(evm.execute_message(black_box(message))?);
    }
    Ok(start.elapsed().as_secs_f64() * 1e9 / calls as f64)
}

fn median(values: &[f64]) -> f64 {
    let mut copy = values.to_vec();
    copy.sort_by(f64::total_cmp);
    copy[copy.len() / 2]
}

fn main() -> Result<(), Box<dyn std::error::Error>> {
    let mut args = std::env::args_os().skip(1);
    let library = args
        .next()
        .ok_or("usage: reth-guillotine-example LIBRARY [tier1|jit]")?;
    let mode = args.next().unwrap_or_else(|| "jit".into());
    if args.next().is_some() || (mode != "jit" && mode != "tier1") {
        return Err("usage: reth-guillotine-example LIBRARY [tier1|jit]".into());
    }
    let jit = mode == "jit";
    let runner = Arc::new(Runner {
        native: Mutex::new(Native::open(Path::new(&library), jit)?),
        frames: AtomicU64::new(0),
    });
    let baseline_cfg = EthEvmConfig::new_with_evm_factory(MAINNET.clone(), Factory(None));
    let native_cfg =
        EthEvmConfig::new_with_evm_factory(MAINNET.clone(), Factory(Some(runner.clone())));
    let env = EthEvmEnv::new(SpecId::OSAKA, BlockEnv::<BaseEvmTypes>::default(), 1);
    let mut baseline = baseline_cfg.evm_with_env(InMemoryDB::default(), env.clone());
    let mut native = native_cfg.evm_with_env(InMemoryDB::default(), env);
    let mut input = vec![0; 32];
    input[31] = 41;
    let mut expected = [0; 32];
    expected[30..].copy_from_slice(&1065u16.to_be_bytes());
    let mut message = Message::<BaseEvmTypes>::default();
    let destination = Address::repeat_byte(0x10);
    message.destination = destination;
    message.call_target = destination;
    message.code_address = destination;
    message.gas_limit = INPUT_GAS;
    message.input = Bytes::from(input).into();
    message.code = Bytecode::new_raw(Bytes::from_static(&PROGRAM));
    let a = baseline.execute_message(&mut message)?;
    let b = native.execute_message(&mut message)?;
    assert_eq!(a, b);
    assert_eq!(a.stop, InstrStop::Return);
    assert_eq!(a.output.as_ref(), expected);
    assert_eq!(INPUT_GAS - a.gas.remaining(), FRAME_GAS);

    sample(&mut baseline, &mut message, WARMUP)?;
    sample(&mut native, &mut message, WARMUP)?;
    let mut baseline_ns = Vec::with_capacity(SAMPLES);
    let mut native_ns = Vec::with_capacity(SAMPLES);
    for index in 0..SAMPLES {
        let mut time_baseline = || sample(&mut baseline, &mut message.clone(), CALLS);
        let mut time_native = || sample(&mut native, &mut message.clone(), CALLS);
        let (a, b) = if index % 2 == 0 {
            (time_baseline()?, time_native()?)
        } else {
            let b = time_native()?;
            (time_baseline()?, b)
        };
        baseline_ns.push(a);
        native_ns.push(b);
    }
    let adapter_frames = runner.frames.load(Ordering::Relaxed);
    assert_eq!(adapter_frames, (1 + WARMUP + CALLS * SAMPLES) as u64);
    let native_frames = if jit {
        let stats = runner
            .native
            .lock()
            .map_err(|error| error.to_string())?
            .jit_stats()?;
        assert!(stats.native_frames >= (WARMUP + CALLS * SAMPLES) as u64);
        assert_eq!(stats.compile_failures, 0);
        stats.native_frames
    } else {
        0
    };
    println!(
        "{{\"mode\":{:?},\"gas_used\":{FRAME_GAS},\"output\":1065,\"warmup\":{WARMUP},\"calls_per_sample\":{CALLS},\"adapter_frames\":{adapter_frames},\"native_frames\":{native_frames},\"baseline_ns\":{baseline_ns:?},\"guillotine_ns\":{native_ns:?},\"baseline_median_ns\":{},\"guillotine_median_ns\":{}}}",
        mode,
        median(&baseline_ns),
        median(&native_ns)
    );
    Ok(())
}
