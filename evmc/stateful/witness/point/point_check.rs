// Exercise the native client provider against the Geth point-evaluation fixture.
use ethrex_guest_program::crypto::{Crypto, NativeCrypto};

fn main() {
    assert_eq!(std::env::var("GUILLOTINE_POINT_MODE").unwrap(), "both");
    let hex = std::env::args().nth(1).expect("hex input");
    assert_eq!(hex.len(), 384);
    let input: Vec<_> = (0..384)
        .step_by(2)
        .map(|i| u8::from_str_radix(&hex[i..i + 2], 16).unwrap())
        .collect();
    assert_eq!(input.len(), 192);
    let z: [u8; 32] = input[32..64].try_into().unwrap();
    let y: [u8; 32] = input[64..96].try_into().unwrap();
    let c: [u8; 48] = input[96..144].try_into().unwrap();
    let p: [u8; 48] = input[144..192].try_into().unwrap();
    std::thread::scope(|scope| {
        for _ in 0..8 {
            scope.spawn(|| NativeCrypto.verify_kzg_proof(&z, &y, &c, &p).unwrap());
        }
    });
    let mut bad_y = y;
    bad_y[31] ^= 1;
    assert!(NativeCrypto.verify_kzg_proof(&z, &bad_y, &c, &p).is_err());
    let mut bad_z = z;
    bad_z[31] ^= 1;
    assert!(NativeCrypto.verify_kzg_proof(&bad_z, &y, &c, &p).is_err());
    let mut bad_proof = p;
    bad_proof[47] ^= 1;
    assert!(
        NativeCrypto
            .verify_kzg_proof(&z, &y, &c, &bad_proof)
            .is_err()
    );
    unsafe extern "C" {
        fn witness_point_report();
    }
    // SAFETY: all worker threads have joined.
    unsafe { witness_point_report() };
}
