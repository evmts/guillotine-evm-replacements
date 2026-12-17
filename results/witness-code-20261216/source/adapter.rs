use std::{env,fs,path::Path,sync::Arc,time::Instant};
use ethrex_common::types::{Block,Genesis,block_execution_witness::{ExtWitness,RpcExecutionWitness}};
use ethrex_guest_program::{crypto::NativeCrypto,l1::validate_blocks_statelessly};
use ethrex_rlp::{decode::RLPDecode,encode::RLPEncode};

fn main() {
 let genesis=Genesis::try_from(Path::new("stock/cmd/ethrex/networks/mainnet/genesis.json")).unwrap();
 assert_eq!(genesis.config.chain_id,1);
 let crypto=Arc::new(NativeCrypto);
 for n in env::args().skip(1) {
 let raw=fs::read(format!("{n}.block")).unwrap();
 let b=Block::decode(&raw).unwrap();
 assert_eq!(b.header.number.to_string(),n);
 assert_eq!(b.encode_to_vec(),raw);
 let input=fs::read(format!("{n}.rlp")).unwrap();
 let w=ExtWitness::decode(&input).unwrap();
 assert_eq!(w.encode_to_vec(),input);
 let mut headers=w.headers;
 headers.sort_by_key(|h|h.number);
 assert_eq!(headers.last().unwrap().hash(),b.header.parent_hash);
 let rpc=RpcExecutionWitness{headers:headers.iter().map(|h|h.encode_to_vec().into()).collect(),codes:w.codes,state:w.state,keys:w.keys};
 let witness=rpc.into_execution_witness(genesis.config.clone(),b.header.number,&headers,crypto.as_ref()).unwrap();
 use ethrex_common::types::block_execution_witness::{begin104,end104,lookup104};
 unsafe extern "C" {fn stop104(); fn start104(cb:unsafe extern "C" fn(*const u8,usize,*mut u8)->i32)->i32;}
 let t=Instant::now();
 let mode=unsafe{start104(lookup104)};
 begin104(mode!=0);
 validate_blocks_statelessly(std::slice::from_ref(&b),witness,crypto.clone()).unwrap();
 unsafe {stop104();}
 end104();
 let ns=t.elapsed().as_nanos();
 println!("{} {:?} {:?} {:?} {} {} {}",n,b.hash(),b.header.state_root,b.header.receipts_root,b.header.gas_used,b.body.transactions.len(),ns);
 }
}
