from std/os import parentDir, `/`
# prepare.sh writes the object at the export root, two levels above execution_chain/evm.
const stateBridgeObject = currentSourcePath().parentDir.parentDir.parentDir / "bridge.o"
{.passl: stateBridgeObject.}
import stint, eth/common/addresses, ../common/evmforks, ../utils/utils, ./code_bytes, ./interpreter/gas_meter

const stateEvmcOsaka = 14.cint

type
  Word = array[32, byte]
  Addr20 = array[20, byte]
  Input = ptr UncheckedArray[byte]
  CallMsg {.bycopy.} = object
    kind, flags, depth: cint
    gas: int64
    recipient, sender: Addr20
    input: Input
    size: int
    value, salt: Word
    codeAddress: Addr20
    code: pointer
    codeSize: int
  ReturnMsg {.bycopy.} = object
    status: cint
    left, refund: int64
    data: Input
    size: int
    release: pointer
    created: Addr20
    padding: array[4, byte]
  Context {.bycopy.} = object
    price: Word
    origin, miner: Addr20
    number, timestamp, limit: int64
    randao, chain, base, blob: Word
    hashes: pointer
    count: int
    initcodes: pointer
    initcount: int
  StateVtable {.bycopy.} = object
    wbLoad: proc(user: pointer, a, k, orig, cur: pointer): cint {.cdecl, gcsafe, raises: [].}
    wbApply: proc(user: pointer, a, recs: pointer, count: uint): cint {.cdecl, gcsafe, raises: [].}
    call: proc(user: pointer, m: ptr CallMsg, r: ptr ReturnMsg) {.cdecl, gcsafe, raises: [].}
    txContext: proc(user: pointer, outTx: ptr Context) {.cdecl, gcsafe, raises: [].}
    accessAccount: proc(user: pointer, a: pointer): cint {.cdecl, gcsafe, raises: [].}
    accountExists: proc(user: pointer, a: pointer): cint {.cdecl, gcsafe, raises: [].}
    getBalance: proc(user: pointer, a, outWord: pointer) {.cdecl, gcsafe, raises: [].}
    getCodeSize: proc(user: pointer, a: pointer): uint {.cdecl, gcsafe, raises: [].}
    getCodeHash: proc(user: pointer, a, outWord: pointer) {.cdecl, gcsafe, raises: [].}
    copyCode: proc(user: pointer, a: pointer, offset: uint, buf: pointer, size: uint): uint {.cdecl, gcsafe, raises: [].}
    selfdestruct: proc(user: pointer, a, beneficiary: pointer): cint {.cdecl, gcsafe, raises: [].}
    getBlockHash: proc(user: pointer, number: int64, outWord: pointer) {.cdecl, gcsafe, raises: [].}
    emitLog: proc(user: pointer, a, data: pointer, dataSize: uint, topics: pointer, topicsCount: uint) {.cdecl, gcsafe, raises: [].}
    getTransient: proc(user: pointer, a, k, outWord: pointer) {.cdecl, gcsafe, raises: [].}
    setTransient: proc(user: pointer, a, k, val: pointer) {.cdecl, gcsafe, raises: [].}
    getStorage: pointer
    setStorage: pointer
    accessStorage: pointer

static:
  doAssert sizeof(CallMsg) == 184
  doAssert sizeof(ReturnMsg) == 72
  doAssert sizeof(Context) == 256
  doAssert sizeof(StateVtable) == 18 * sizeof(pointer)

proc stateMode(): cint {.importc: "state_mode", gcsafe.}
proc stateNative(pre: cint) {.importc: "state_native", gcsafe.}
proc stateOutput(r: ptr ReturnMsg, data: pointer, len: int) {.importc: "state_output", gcsafe.}
proc stateFree(r: ptr ReturnMsg) {.importc: "state_free", gcsafe.}
proc stateRunV2(c: pointer, vt: ptr StateVtable, rev: cint, m: ptr CallMsg, r: ptr ReturnMsg) {.importc: "state_run_v2", gcsafe.}
proc execCallOrCreate*(cParam: Computation) {.gcsafe.}

var stateModeCached {.threadvar.}: int8

proc stateModeFast(): bool {.inline, gcsafe.} =
  if stateModeCached == 0:
    stateModeCached = if stateMode() != 0: 1'i8 else: -1'i8
  stateModeCached > 0

proc subCall(c: Computation, m: ptr CallMsg, r: ptr ReturnMsg) {.gcsafe.} =
  doAssert m.depth == c.msg.depth + 1
  let msg = Message(
    kind: CallKind(m.kind),
    depth: m.depth,
    gas: uint64(m.gas),
    currentTarget: addresses.Address(m.recipient),
    sender: addresses.Address(m.sender),
    codeAddress: addresses.Address(m.codeAddress),
    value: UInt256.fromBytesBE(m.value),
  )
  if (m.flags and 1) != 0:
    msg.flags.incl MsgFlags.Static
  template inputBytes: untyped = m.input.toOpenArray(0, m.size - 1)
  var code: CodeBytesRef
  if msg.isCreate:
    msg.currentTarget = if msg.kind == CallKind.Create:
      generateContractAddress(c.vmState, msg.sender)
    else:
      generateSafeAddress(msg.sender, Bytes32(m.salt), inputBytes)
    code = CodeBytesRef.init(inputBytes)
  else:
    msg.borrowData(inputBytes)
    # The engine charged both warm/cold accesses. Use its resolved target once.
    if (m.flags and 2) != 0:
      msg.flags.incl MsgFlags.Delegated
      code = c.vmState.readOnlyLedger.getCode(msg.codeAddress)
    elif isPrecompile(c.fork, msg.codeAddress):
      msg.flags.incl MsgFlags.Precompile
    else:
      code = c.vmState.readOnlyLedger.getCode(msg.codeAddress)
  let child = newComputation(c.vmState, false, msg, code)
  if msg.isCreate and (not child.incrementNonce() or not child.accountDeployable()):
    r.status = 1
    r.left = if child.shouldBurnGas: 0'i64 else: m.gas
    child.dispose()
    return
  execCallOrCreate(child)
  r.left = if child.shouldBurnGas: 0'i64 else: int64(child.gasMeter.executionGasLeft)
  if child.isSuccess:
    r.status = 0
    r.created = msg.currentTarget.data
    r.refund = child.gasMeter.refundCounter
    child.gasMeter.refundCounter = 0
    c.merge(child)
  elif child.error.status == StatusCode.Revert:
    r.status = 2
  else:
    r.status = 1
  if r.status in [0.cint, 2.cint] and child.output.len > 0:
    stateOutput(r, child.output.baseAddr, child.output.len)

proc nimWbLoad(user: pointer, a, k, orig, cur: pointer): cint {.cdecl, gcsafe.} =
  let c {.cursor.} = cast[Computation](user)
  let address = cast[ptr addresses.Address](a)[]
  if address != c.msg.currentTarget:
    return -1
  let ledger = c.vmState.ledger
  let key = UInt256.fromBytesBE(cast[ptr Word](k)[])
  let warm = ledger.inAccessList(address, key)
  if not warm:
    ledger.accessList(address, key)
  cast[ptr Word](orig)[] = ledger.getCommittedStorage(address, key).toBytesBE
  cast[ptr Word](cur)[] = ledger.getStorage(address, key).toBytesBE
  cint(warm)

proc nimWbApply(user: pointer, a, recs: pointer, count: uint): cint {.cdecl, gcsafe.} =
  let c {.cursor.} = cast[Computation](user)
  let address = cast[ptr addresses.Address](a)[]
  if address != c.msg.currentTarget or MsgFlags.Static in c.msg.flags or count == 0 or count > 64:
    return 0
  let ledger = c.vmState.ledger
  let records = cast[ptr UncheckedArray[array[3, Word]]](recs)
  for i in 0 ..< int(count):
    let key = UInt256.fromBytesBE(records[i][0])
    if ledger.getStorage(address, key) != UInt256.fromBytesBE(records[i][1]):
      return 0
    ledger.setStorage(address, key, UInt256.fromBytesBE(records[i][2]))
  1

proc nimCall(user: pointer, m: ptr CallMsg, r: ptr ReturnMsg) {.cdecl, gcsafe.} =
  let c {.cursor.} = cast[Computation](user)
  subCall(c, m, r)

proc nimTx(user: pointer, t: ptr Context) {.cdecl, gcsafe.} =
  let c {.cursor.} = cast[Computation](user)
  t.price = c.getGasPrice.toBytesBE
  t.origin = c.getOrigin.data
  t.miner = c.getCoinbase.data
  t.number = int64(c.getBlockNumber)
  t.timestamp = int64(c.getTimestamp)
  t.limit = int64(c.getGasLimit)
  t.randao = c.vmState.blockCtx.prevRandao.data
  t.chain = c.getChainId.toBytesBE
  t.base = uint64(c.getBaseFee).u256.toBytesBE
  t.blob = c.getBlobBaseFee.toBytesBE
  t.count = c.getVersionedHashesLen
  if t.count > 0:
    t.hashes = unsafeAddr c.getVersionedHash(0)

proc nimAccessAccount(user: pointer, a: pointer): cint {.cdecl, gcsafe.} =
  let c {.cursor.} = cast[Computation](user)
  let address = cast[ptr addresses.Address](a)[]
  let ledger = c.vmState.ledger
  if ledger.inAccessList(address):
    return 1
  ledger.accessList(address)
  0

proc nimAccountExists(user: pointer, a: pointer): cint {.cdecl, gcsafe.} =
  let c {.cursor.} = cast[Computation](user)
  cint(c.accountExistsOrAlive(cast[ptr addresses.Address](a)[]))

proc nimGetBalance(user: pointer, a, outWord: pointer) {.cdecl, gcsafe.} =
  let c {.cursor.} = cast[Computation](user)
  cast[ptr Word](outWord)[] = c.getBalance(cast[ptr addresses.Address](a)[]).toBytesBE

proc nimGetCodeSize(user: pointer, a: pointer): uint {.cdecl, gcsafe.} =
  let c {.cursor.} = cast[Computation](user)
  uint(c.getCodeSize(cast[ptr addresses.Address](a)[]))

proc nimGetCodeHash(user: pointer, a, outWord: pointer) {.cdecl, gcsafe.} =
  let c {.cursor.} = cast[Computation](user)
  cast[ptr Word](outWord)[] = c.getCodeHash(cast[ptr addresses.Address](a)[]).data

proc nimCopyCode(user: pointer, a: pointer, offset: uint, buf: pointer, size: uint): uint {.cdecl, gcsafe.} =
  let c {.cursor.} = cast[Computation](user)
  let code = c.getCode(cast[ptr addresses.Address](a)[])
  if not code.isNil and offset < uint(code.len):
    let n = min(uint(code.len) - offset, size)
    if n > 0:
      copyMem(buf, unsafeAddr code.bytes[offset], int(n))
    return n
  0

proc nimSelfdestruct(user: pointer, a, beneficiary: pointer): cint {.cdecl, gcsafe.} =
  let c {.cursor.} = cast[Computation](user)
  discard a
  c.execSelfDestruct(cast[ptr addresses.Address](beneficiary)[])
  1 # Prague/Osaka pays no SELFDESTRUCT refund

proc nimGetBlockHash(user: pointer, number: int64, outWord: pointer) {.cdecl, gcsafe.} =
  let c {.cursor.} = cast[Computation](user)
  cast[ptr Word](outWord)[] = c.getBlockHash(uint64(number)).data

proc nimEmitLog(user: pointer, a, data: pointer, dataSize: uint, topics: pointer, topicsCount: uint) {.cdecl, gcsafe.} =
  let c {.cursor.} = cast[Computation](user)
  var log: Log
  copyMem(addr log.address, a, 20)
  if dataSize > 0:
    log.data = @(cast[Input](data).toOpenArray(0, int(dataSize) - 1))
  if topicsCount > 0:
    log.topics = newSeqOfCap[Topic](int(topicsCount))
    let topicArr = cast[ptr UncheckedArray[Word]](topics)
    for i in 0 ..< int(topicsCount):
      log.topics.add Topic(topicArr[i])
  c.addLogEntry(log)

proc nimGetTransient(user: pointer, a, k, outWord: pointer) {.cdecl, gcsafe.} =
  let c {.cursor.} = cast[Computation](user)
  discard a
  cast[ptr Word](outWord)[] = c.getTransientStorage(UInt256.fromBytesBE(cast[ptr Word](k)[])).toBytesBE

proc nimSetTransient(user: pointer, a, k, val: pointer) {.cdecl, gcsafe.} =
  let c {.cursor.} = cast[Computation](user)
  discard a
  c.setTransientStorage(
    UInt256.fromBytesBE(cast[ptr Word](k)[]),
    UInt256.fromBytesBE(cast[ptr Word](val)[]),
  )

let nimStateVtable = StateVtable(
  wbLoad: nimWbLoad,
  wbApply: nimWbApply,
  call: nimCall,
  txContext: nimTx,
  accessAccount: nimAccessAccount,
  accountExists: nimAccountExists,
  getBalance: nimGetBalance,
  getCodeSize: nimGetCodeSize,
  getCodeHash: nimGetCodeHash,
  copyCode: nimCopyCode,
  selfdestruct: nimSelfdestruct,
  getBlockHash: nimGetBlockHash,
  emitLog: nimEmitLog,
  getTransient: nimGetTransient,
  setTransient: nimSetTransient,
  getStorage: nil,
  setStorage: nil,
  accessStorage: nil,
)

proc executeStateful(c: Computation) {.gcsafe.} =
  doAssert c.fork == FkOsaka and not c.tracingEnabled
  if c.stack.isNil:
    return
  var m = CallMsg(
    kind: cint(c.msg.kind),
    flags: cint(MsgFlags.Static in c.msg.flags),
    depth: cint(c.msg.depth),
    gas: int64(c.gasMeter.executionGasLeft),
    recipient: c.msg.currentTarget.data,
    sender: c.msg.sender.data,
    input: cast[Input](c.msg.data.baseAddr),
    size: c.msg.data.len,
    value: c.msg.value.toBytesBE,
    codeAddress: c.msg.codeAddress.data,
    code: c.code.bytes.baseAddr,
    codeSize: c.code.len,
  )
  var r: ReturnMsg
  stateRunV2(cast[pointer](c), unsafeAddr nimStateVtable, stateEvmcOsaka, addr m, addr r)
  defer:
    if not r.release.isNil:
      stateFree(addr r)
  if r.size > 0:
    c.output = @(r.data.toOpenArray(0, r.size - 1))
  c.gasMeter.executionGasUsed += uint64(m.gas - r.left)
  c.gasMeter.executionGasLeft = uint64(r.left)
  case r.status
  of 0: c.gasMeter.refundGas(r.refund)
  of 2: c.setError(StatusCode.Revert, false)
  of 3: c.setError(StatusCode.OutOfGas, true)
  else: c.setError(StatusCode.Failure, true)
