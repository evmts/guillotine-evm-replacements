// Append to the instrumented block_execution_witness.rs in a separate test tree.
pub fn check_identity(crypto: &dyn Crypto) {
    fn probe(data: &[u8]) -> Option<[u8; 32]> {
        let mut out = [0; 32];
        // SAFETY: The input and writable result are live and disjoint for the call.
        let hit = unsafe { lookup104(data.as_ptr(), data.len(), out.as_mut_ptr()) };
        assert!(matches!(hit, 0 | 1));
        (hit == 1).then_some(out)
    }

    let raw = Bytes::from(vec![0x60, 0x80, 0x60, 0x40, 0x52]);
    let digest = crypto.keccak256(&raw);
    let original = Code::from_bytecode(raw.clone(), crypto);
    let duplicate = Code::from_bytecode(raw.clone(), crypto);
    assert_ne!(original.code().as_ptr(), duplicate.code().as_ptr());
    assert_eq!(probe(original.code()), None);
    begin104(true);
    note104(&original);
    let alias = original.code_bytes();
    drop(original);
    assert_eq!(probe(&alias), Some(digest));
    assert_eq!(probe(&alias[1..]), None);
    assert_eq!(probe(&alias[..4]), None);
    assert_eq!(probe(duplicate.code()), None);
    assert_eq!(probe(&[]), None);
    std::thread::scope(|scope| {
        scope.spawn(|| assert_eq!(probe(&alias), None)).join().unwrap();
    });
    end104();
    assert_eq!(probe(&alias), None);
    begin104(false);
    note104(&duplicate);
    assert_eq!(probe(duplicate.code()), None);
    end104();

    begin104(true);
    let large = Code::from_bytecode(vec![0u8; 24577].into(), crypto);
    note104(&large);
    assert_eq!(probe(large.code()), None);
    let limit = Code::from_bytecode(vec![0x42; 24576].into(), crypto);
    note104(&limit);
    assert_eq!(probe(limit.code()), Some(crypto.keccak256(limit.code())));
    for i in 1..=1024u32 {
        let code = Code::from_bytecode(i.to_le_bytes().to_vec().into(), crypto);
        note104(&code);
        let expected = (i < 1024).then_some(crypto.keccak256(code.code()));
        assert_eq!(probe(code.code()), expected);
    }
    assert_eq!(probe(limit.code()), Some(crypto.keccak256(limit.code())));
    end104();
}
