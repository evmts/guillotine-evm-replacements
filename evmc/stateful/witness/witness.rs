use ethrex_common::types::{
    Block, Genesis,
    block_execution_witness::{ExtWitness, RpcExecutionWitness},
};
use ethrex_guest_program::{crypto::NativeCrypto, l1::validate_blocks_statelessly};
use ethrex_rlp::{decode::RLPDecode, encode::RLPEncode};
use std::{env, fs, path::Path, sync::Arc, time::Instant};

unsafe extern "C" {
    fn witness_code_begin() -> i32;
    fn witness_code_end(counts: *mut u64) -> i32;
}

// No Send or Sync implementation. The TLS scope belongs to this OS thread.
struct Scope<'a>(&'a mut [u64; 5], std::marker::PhantomData<*const ()>);
impl Drop for Scope<'_> {
    fn drop(&mut self) {
        // SAFETY: Both start and teardown are synchronous on the same thread.
        let ok = unsafe { witness_code_end(self.0.as_mut_ptr()) };
        assert_eq!(ok, 1);
    }
}

fn main() {
    let genesis =
        Genesis::try_from(Path::new("stock/cmd/ethrex/networks/mainnet/genesis.json")).unwrap();
    assert_eq!(genesis.config.chain_id, 1);
    let crypto = Arc::new(NativeCrypto);
    for n in env::args().skip(1) {
        let raw = fs::read(format!("{n}.block")).unwrap();
        let b = Block::decode(&raw).unwrap();
        assert_eq!(b.header.number.to_string(), n);
        assert_eq!(b.encode_to_vec(), raw);
        let input = fs::read(format!("{n}.rlp")).unwrap();
        let w = ExtWitness::decode(&input).unwrap();
        assert_eq!(w.encode_to_vec(), input);
        let mut headers = w.headers;
        headers.sort_by_key(|h| h.number);
        assert_eq!(headers.last().unwrap().hash(), b.header.parent_hash);
        let expected = w.codes.len() as u64;
        let rpc = RpcExecutionWitness {
            headers: headers.iter().map(|h| h.encode_to_vec().into()).collect(),
            codes: w.codes,
            state: w.state,
            keys: w.keys,
        };
        let witness = rpc
            .into_execution_witness(
                genesis.config.clone(),
                b.header.number,
                &headers,
                crypto.as_ref(),
            )
            .unwrap();
        let mut counts = [0u64; 5];
        let t = Instant::now();
        // SAFETY: This synchronous call starts a new same-thread scope.
        let mode = unsafe { witness_code_begin() };
        assert!((0..=5).contains(&mode));
        let scope = Scope(&mut counts, std::marker::PhantomData);
        validate_blocks_statelessly(std::slice::from_ref(&b), witness, crypto.clone()).unwrap();
        drop(scope);
        let ns = t.elapsed().as_nanos();
        if mode != 0 {
            let [prepared, hits, misses, total, bytes] = counts;
            assert_eq!(prepared, expected, "witness code count mismatch");
            eprintln!("WITNESS_CODE {prepared} {hits} {misses} {total} {bytes}");
        }
        println!(
            "{} {:?} {:?} {:?} {} {} {}",
            n,
            b.hash(),
            b.header.state_root,
            b.header.receipts_root,
            b.header.gas_used,
            b.body.transactions.len(),
            ns
        );
    }
}
