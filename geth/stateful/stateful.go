package vm

import (
	"errors"
	"math/big"
	"unsafe"

	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/core/state"
	"github.com/ethereum/go-ethereum/core/tracing"
	"github.com/ethereum/go-ethereum/core/types"
	s "github.com/ethereum/go-ethereum/core/vm/stateful"
	"github.com/ethereum/go-ethereum/crypto"
	"github.com/ethereum/go-ethereum/params"
	"github.com/holiman/uint256"
)

var (
	zeroUint256      = new(uint256.Int)
	errEvmcUndefined = errors.New("EVMC undefined instruction")
	errEvmcHalt      = errors.New("EVMC exceptional halt")
)

const directPoolSlots = 64

type codeHashMeta struct {
	h0, h1, h2, h3 uint64
	size           uint32
}

var (
	emptyCodeHashWords = *(*[4]uint64)(unsafe.Pointer(&types.EmptyCodeHash))
)

func addrEq(a, b *common.Address) bool {
	return *(*uint32)(unsafe.Pointer(&a[16])) == *(*uint32)(unsafe.Pointer(&b[16])) &&
		*(*uint64)(unsafe.Pointer(&a[8])) == *(*uint64)(unsafe.Pointer(&b[8])) &&
		*(*uint64)(unsafe.Pointer(&a[0])) == *(*uint64)(unsafe.Pointer(&b[0]))
}

func wordIsZero(w *s.Word) bool {
	p := (*[4]uint64)(unsafe.Pointer(w))
	return (p[0] | p[1] | p[2] | p[3]) == 0
}

type directPoolSlot struct {
	frames   [64]directFrame
	codeMeta [256]codeHashMeta
}

var (
	directPool [directPoolSlots]directPoolSlot
)

type directFrame struct {
	prevCaller     common.Address
	prevAddr       common.Address
	prevVal        uint256.Int
	jLen, revLen   int
	prevReadOnly   bool
	prevAddrExists bool
}

type stateHost struct {
	e                 *EVM
	db                *state.StateDB
	caller            common.Address
	addr              common.Address
	val               uint256.Int
	tmpVal            uint256.Int
	directFrames      []directFrame
	codeMeta          *[256]codeHashMeta
	addrExists        bool
	stdPrecompiles    bool
	maxLowPrecompile  byte
	hasP256Precompile bool
}

func (h *stateHost) ensureDirectFrames() {
	if cap(h.directFrames) == 0 {
		h.directFrames = make([]directFrame, 0, 8)
	}
}

func (h *stateHost) isPrecompile(target common.Address) bool {
	if h.stdPrecompiles {
		if *(*uint64)(unsafe.Pointer(&target[0])) != 0 ||
			*(*uint64)(unsafe.Pointer(&target[8])) != 0 ||
			*(*uint16)(unsafe.Pointer(&target[16])) != 0 {
			return false
		}
		if target[18] == 0 {
			return target[19] >= 1 && target[19] <= h.maxLowPrecompile
		}
		return h.hasP256Precompile && target[18] == 1 && target[19] == 0
	}
	_, ok := h.e.precompiles[target]
	return ok
}

func (h *stateHost) Query(op int, a, b s.Address, k, v s.Word, n uint64, data []byte, topics []s.Word) (out s.Word, num uint64) {
	e := h.e
	d := e.StateDB
	switch op {
	case s.Exists:
		num = s.Bool(!d.Empty(a))
	case s.Get:
		out = d.GetState(a, k)
	case s.Set:
		if db, ok := d.(*state.StateDB); ok {
			current, orig := db.GuillotineStore(a, k, v)
			return out, s.Storage(orig, current, v)
		}
		current, orig := d.GetStateAndCommittedState(a, k)
		num = s.Storage(orig, current, v)
		if current != v {
			d.SetState(a, k, v)
		}
	case s.Balance:
		out = d.GetBalance(a).Bytes32()
	case s.Size:
		num = uint64(d.GetCodeSize(a))
	case s.Hash:
		if !d.Empty(a) {
			out = d.GetCodeHash(a)
		}
	case s.Copy:
		code := d.GetCode(a)
		if n < uint64(len(code)) {
			num = uint64(copy(data, code[n:]))
		}
	case s.Destroy:
		num = s.Bool(!d.HasSelfDestructed(a))
		var bal uint256.Int
		bal.Set(d.GetBalance(a))
		fresh := d.IsNewContract(a)
		if a != b || fresh {
			d.SubBalance(a, &bal, tracing.BalanceDecreaseSelfdestruct)
		}
		if a != b {
			d.AddBalance(b, &bal, tracing.BalanceIncreaseSelfdestruct)
		}
		if fresh {
			d.SelfDestruct(a)
		}
	case s.Blockhash:
		if n < e.Context.BlockNumber.Uint64() && e.Context.BlockNumber.Uint64()-n <= 256 {
			out = e.Context.GetHash(n)
		}
	case s.Log:
		var topicSlice []common.Hash
		if len(topics) > 0 {
			topicSlice = make([]common.Hash, len(topics))
			for i, t := range topics {
				topicSlice[i] = t
			}
		}
		d.AddLog(&types.Log{
			Address:     a,
			Topics:      topicSlice,
			Data:        common.CopyBytes(data),
			BlockNumber: e.Context.BlockNumber.Uint64(),
		})
	case s.Warm:
		num = s.Bool(d.AddressInAccessList(a))
		if num == 0 {
			d.AddAddressToAccessList(a)
		}
	case s.Slot:
		if db, ok := d.(*state.StateDB); ok {
			return out, s.Bool(db.GuillotineWarmSlot(a, k))
		}
		_, ok := d.SlotInAccessList(a, k)
		num = s.Bool(ok)
		if !ok {
			d.AddSlotToAccessList(a, k)
		}
	case s.Tload:
		out = d.GetTransientState(a, k)
	case s.Tstore:
		d.SetTransientState(a, k, v)
	default:
		panic("unrecognized EVMC operation")
	}
	return
}

func (h *stateHost) Call(m s.Message) (r s.Result) {
	e := h.e
	budget := NewGasBudget(m.Gas, 0)
	value := zeroUint256
	if m.Value != (s.Word{}) {
		var val uint256.Int
		val.SetBytes32(m.Value[:])
		value = &val
	}
	var err error
	var created common.Address
	save := e.frameRefund
	e.frameRefund = 0
	oldDelegate := e.evmcDelegate
	oldDelegateVal := e.evmcDelegateVal
	e.evmcDelegate = nil
	if m.Delegated {
		e.evmcDelegateVal = m.CodeAddress
		e.evmcDelegate = &e.evmcDelegateVal
	}
	defer func() {
		e.frameRefund = save
		e.evmcDelegateVal = oldDelegateVal
		e.evmcDelegate = oldDelegate
	}()
	switch m.Kind {
	case 0:
		if m.Static {
			r.Output, budget, err = e.StaticCall(h.addr, m.To, m.Input, budget)
		} else {
			r.Output, budget, err = e.Call(h.addr, m.To, m.Input, budget, value)
		}
	case 1:
		r.Output, budget, err = e.DelegateCall(h.caller, h.addr, m.CodeAddress, m.Input, budget, &h.val)
	case 2:
		r.Output, budget, err = e.CallCode(h.addr, m.CodeAddress, m.Input, budget, value)
	case 3:
		r.Output, created, budget, err = e.Create(h.addr, m.Input, budget, value)
	case 4:
		var salt uint256.Int
		salt.SetBytes32(m.Salt[:])
		r.Output, created, budget, err = e.Create2(h.addr, m.Input, budget, value, &salt)
	default:
		panic("unsupported child message")
	}

	r.Left = budget.ExecutionGas
	if err == nil {
		r.Refund = e.frameRefund
		r.Created = created
		if m.Kind >= 3 {
			r.Output = nil
		}
	} else if errors.Is(err, ErrExecutionReverted) {
		r.Status = 2
	} else {
		r.Status = 1
		r.Output = nil
	}
	return
}

func bigWord(x *big.Int) (w s.Word) {
	if x != nil {
		x.FillBytes(w[:])
	}
	return
}

func blobHashView(hashes []common.Hash) []s.Word {
	if len(hashes) == 0 {
		return nil
	}
	if unsafe.Sizeof(common.Hash{}) != unsafe.Sizeof(s.Word{}) {
		panic("hash size mismatch")
	}
	return unsafe.Slice((*s.Word)(unsafe.Pointer(unsafe.SliceData(hashes))), len(hashes))
}

func (e *EVM) Run(c *Contract, input []byte, readOnly bool) (out []byte, err error) {
	gas := c.Gas.ExecutionGas
	depth := e.depth
	var r s.Result
	if !s.Replacement {
		out, err = e.runStock(c, input, readOnly)
		r.Left = c.Gas.ExecutionGas
		r.Output = out
		if err != nil {
			r.Status = 1
			if errors.Is(err, ErrExecutionReverted) {
				r.Status = 2
			} else {
				r.Left = 0
			}
		}
	} else {
		out, r, err = e.runGuillotine(c, input, readOnly, depth, gas)
	}
	e.frameTrace.Record(depth, gas, e.Config.BenchmarkPrefetch, c.IsSystemCall, c.Address(), r)
	return
}

func (e *EVM) runGuillotine(c *Contract, input []byte, readOnly bool, depth int, gas uint64) (out []byte, r s.Result, err error) {
	if depth == 0 {
		if !e.chainRules.IsCancun || e.chainRules.IsAmsterdam || e.Config.Tracer != nil || len(e.Config.ExtraEips) != 0 {
			panic("unsupported fork or trace configuration")
		}
	}
	db, ok := e.StateDB.(*state.StateDB)
	if !ok {
		panic("unsupported state hooks")
	}
	jLen, revLen := db.GuillotineJournalMark()
	prev := e.readOnly
	e.readOnly = prev || readOnly
	e.returnData = nil
	e.depth++
	h := &e.host
	prevCaller := h.caller
	prevAddr := h.addr
	prevVal := h.val
	prevDB := h.db
	prevAddrExists := h.addrExists
	h.e = e
	h.db = db
	h.caller = c.Caller()
	toRaw := c.Address()
	h.addr = toRaw
	if cv := c.Value(); cv != nil {
		h.val = *cv
	} else {
		h.val.Clear()
	}
	ownPool := depth == 0
	ownStack := depth == 0 && e.workerHosts == nil
	if ownStack {
		e.workerHosts = s.AcquireHostStackFor(uintptr(unsafe.Pointer(e)))
	}
	if ownPool {
		if idx := e.workerHosts.PoolSlot(); idx >= 0 {
			ps := &directPool[idx]
			h.directFrames = ps.frames[:0]
			h.codeMeta = &ps.codeMeta
		} else {
			h.directFrames = nil
			h.codeMeta = nil
		}
		h.stdPrecompiles = *(*unsafe.Pointer)(unsafe.Pointer(&e.precompiles)) == *(*unsafe.Pointer)(unsafe.Pointer(activePrecompiledContracts(e.chainRules)))
		if h.stdPrecompiles {
			if e.chainRules.IsOsaka {
				h.maxLowPrecompile = 0x11
				h.hasP256Precompile = true
			} else if e.chainRules.IsPrague {
				h.maxLowPrecompile = 0x11
				h.hasP256Precompile = false
			} else {
				h.maxLowPrecompile = 0x0a
				h.hasP256Precompile = false
			}
		}
	}
	defer func() {
		if ownPool {
			h.directFrames = nil
			h.codeMeta = nil
		}
		if ownStack && e.workerHosts != nil {
			s.ReleaseHostStack(e.workerHosts)
			e.workerHosts = nil
		}
		h.caller = prevCaller
		h.addr = prevAddr
		h.val = prevVal
		h.db = prevDB
		h.addrExists = prevAddrExists
		e.depth--
		e.readOnly = prev
		if x := recover(); x != nil {
			db.GuillotineRevertMark(jLen, revLen)
			panic(x)
		}
	}()
	var hashes []s.Word
	if depth == 0 {
		hashes = blobHashView(e.BlobHashes)
	}
	var valWord s.Word
	if !h.val.IsZero() {
		valWord = h.val.Bytes32()
	}
	codeAddr := toRaw
	if e.evmcDelegate != nil {
		codeAddr = *e.evmcDelegate
	}
	var (
		codeHash    s.Word
		hasCodeHash bool
	)
	if !c.IsDeployment && len(c.Code) > 0 {
		if c.CodeHash != (common.Hash{}) && c.CodeHash != types.EmptyCodeHash {
			codeHash = c.CodeHash
			hasCodeHash = true
		} else {
			hashAddr := codeAddr
			raw := db.GetCode(codeAddr)
			if e.evmcDelegate == nil && e.chainRules.IsPrague && len(raw) == 23 {
				if delTarget, ok := types.ParseDelegation(raw); ok {
					hashAddr = delTarget
					raw = db.GetCode(delTarget)
				}
			}
			if len(raw) == len(c.Code) && unsafe.SliceData(raw) == unsafe.SliceData(c.Code) {
				if ch := db.GetCodeHash(hashAddr); ch != (common.Hash{}) && ch != types.EmptyCodeHash {
					codeHash = ch
					hasCodeHash = true
				}
			}
		}
	}
	if hasCodeHash && e.evmcDelegate == nil {
		h.addrExists = true
	} else {
		h.addrExists = db.Exist(toRaw)
	}
	rev := 12
	if e.chainRules.IsOsaka {
		rev = 14
	} else if e.chainRules.IsPrague {
		rev = 13
	}
	m := s.Message{
		Stack:        e.workerHosts,
		Revision:     rev,
		From:         c.Caller(),
		To:           toRaw,
		CodeAddress:  codeAddr,
		Value:        valWord,
		CodeHash:     codeHash,
		HasCodeHash:  hasCodeHash,
		Gas:          gas,
		Static:       e.readOnly,
		BorrowOutput: depth > 0 && !c.IsDeployment && e.Config.Tracer == nil,
		Depth:        depth,
		Input:        input,
	}
	r = s.ExecuteLazy(h, hashes, depth > 0, &m, c.Code)
	if !c.Gas.ChargeExecutionOnly(gas - r.Left) {
		panic("invalid gas")
	}
	out = r.Output
	err = frameError(r.Status)
	e.frameRefund = r.Refund
	if depth == 0 && r.Status == 0 {
		if r.Refund < 0 {
			e.StateDB.SubRefund(uint64(-r.Refund))
		} else if r.Refund > 0 {
			e.StateDB.AddRefund(uint64(r.Refund))
		}
	}
	return
}

func frameError(status int) error {
	switch status {
	case 0:
		return nil
	case 2:
		return ErrExecutionReverted
	case 3:
		return ErrOutOfGas
	case 4:
		return &ErrInvalidOpCode{opcode: INVALID}
	case 5:
		return errEvmcUndefined
	case 6:
		return &ErrStackOverflow{}
	case 7:
		return &ErrStackUnderflow{}
	case 8:
		return ErrInvalidJump
	case 9:
		return ErrReturnDataOutOfBounds
	case 11:
		return ErrWriteProtection
	case 10:
		return ErrDepth
	case 13:
		return ErrInvalidCode
	case 17:
		return ErrInsufficientBalance
	case 1, 12, 14:
		return errEvmcHalt
	default:
		panic("unhandled EVMC status")
	}
}

func (h *stateHost) FillTx() s.Tx {
	e := h.e
	x := e.Context
	t := s.Tx{
		Origin: e.Origin,
		Miner:  x.Coinbase,
		Number: x.BlockNumber.Uint64(),
		Time:   x.Time,
		Limit:  x.GasLimit,
		Base:   bigWord(x.BaseFee),
		Blob:   bigWord(x.BlobBaseFee),
		Chain:  bigWord(e.chainConfig.ChainID),
	}
	if x.Random != nil {
		t.Random = *x.Random
	}
	if e.GasPrice != nil {
		t.Price = e.GasPrice.Bytes32()
	}
	return t
}

func (h *stateHost) PrepareFastCall(req *s.FastCallReq, prep *s.FastCallPrep) {
	e := h.e
	db := h.db
	target := common.Address(req.CodeAddress)
	needCallerExist := req.Kind == 0 && !req.Static && !isSystemCall(h.addr)
	warm := db.GuillotineWarmAddress(target)
	var (
		fastCode    []byte
		fastOK      bool
		codeSize    int
		code23      [23]byte
		hintState   uint8
		codeHash    common.Hash
		hasCodeHash bool
	)
	if req.HasHashedExec && db.Witness() == nil {
		codeHash = db.GetCodeHash(target)
		hw := (*[4]uint64)(unsafe.Pointer(&codeHash))
		if (hw[0]|hw[1]|hw[2]|hw[3]) != 0 && !(hw[0] == emptyCodeHashWords[0] && hw[1] == emptyCodeHashWords[1] && hw[2] == emptyCodeHashWords[2] && hw[3] == emptyCodeHashWords[3]) {
			if h.codeMeta != nil {
				idx := codeHash[0]
				if cm := &h.codeMeta[idx]; cm.h0 == hw[0] && cm.h1 == hw[1] && cm.h2 == hw[2] && cm.h3 == hw[3] && cm.size > 0 {
					codeSize = int(cm.size)
					hasCodeHash = true
					hintState = 1
					fastOK = !needCallerExist || h.addrExists
				}
			}
			if !hasCodeHash {
				raw := db.GetCode(target)
				n := len(raw)
				if n == 23 {
					copy(code23[:], raw)
					codeSize = 23
					hintState = 2
				} else if n > 0 {
					if h.codeMeta != nil {
						h.codeMeta[codeHash[0]] = codeHashMeta{h0: hw[0], h1: hw[1], h2: hw[2], h3: hw[3], size: uint32(n)}
					}
					codeSize = n
					fastCode = raw
					hasCodeHash = true
					hintState = 1
					fastOK = !needCallerExist || h.addrExists
				}
			}
		} else if hw[0] == emptyCodeHashWords[0] && hw[1] == emptyCodeHashWords[1] && hw[2] == emptyCodeHashWords[2] && hw[3] == emptyCodeHashWords[3] {
			hintState = 1
		}
	} else {
		exist, raw := db.GuillotineExistAndCode(target)
		if exist {
			n := len(raw)
			if n == 23 {
				copy(code23[:], raw)
				codeSize = 23
				hintState = 2
			} else if n > 0 {
				codeSize = n
				fastCode = raw
				hintState = 1
				fastOK = !needCallerExist || h.addrExists
				if fastOK && req.HasHashedExec {
					if ch := db.GetCodeHash(target); ch != (common.Hash{}) && ch != types.EmptyCodeHash {
						codeHash = ch
						hasCodeHash = true
					}
				}
			} else {
				hintState = 1
			}
		}
	}
	var extraGas uint64
	if !warm {
		extraGas = req.ColdSurcharge
	}
	if fastOK {
		if extraGas > req.AvailableGas {
			*prep = s.FastCallPrep{OOG: true, ExtraGas: extraGas}
			return
		}
		rem := req.AvailableGas - extraGas
		maxFwd := rem - rem/64
		fwd := req.RequestedGas
		if fwd > maxFwd {
			fwd = maxFwd
		}
		zeroVal := wordIsZero(&req.Value)
		if req.TryDirect && e.Config.Tracer == nil && req.Kind <= 2 && len(h.directFrames) < 64 && e.depth <= int(params.CallCreateDepth) &&
			(zeroVal || req.Kind == 1) {
			if !h.isPrecompile(target) {
				jLen, revLen := db.GuillotineJournalMark()
				caller := h.addr
				var (
					childCaller     common.Address
					childAddr       common.Address
					childVal        uint256.Int
					childStatic     = e.readOnly
					childAddrExists = h.addrExists
					useReqAddr      = false
				)
				switch req.Kind {
				case 0:
					childCaller = caller
					childAddr = target
					childAddrExists = true
					if req.Static {
						childStatic = true
					}
					reqSender := common.Address(req.Sender)
					reqTo := common.Address(req.To)
					useReqAddr = zeroVal && addrEq(&reqSender, &caller) && addrEq(&reqTo, &target)
				case 1:
					childCaller = h.caller
					childAddr = caller
					childVal = h.val
				case 2:
					childCaller = caller
					childAddr = caller
				}
				h.ensureDirectFrames()
				h.directFrames = append(h.directFrames, directFrame{
					prevCaller:     h.caller,
					prevAddr:       h.addr,
					prevVal:        h.val,
					jLen:           jLen,
					revLen:         revLen,
					prevReadOnly:   e.readOnly,
					prevAddrExists: h.addrExists,
				})
				e.depth++
				e.readOnly = childStatic
				h.caller = childCaller
				h.addr = childAddr
				h.val = childVal
				h.addrExists = childAddrExists
				prep.OOG = false
				prep.HasDelegate = false
				prep.Mode = 1
				prep.Static = childStatic
				prep.HasCodeHash = hasCodeHash
				prep.UseReqAddr = useReqAddr
				if !useReqAddr {
					prep.Sender = childCaller
					prep.Recipient = childAddr
					prep.CodeAddress = childAddr
					prep.FetchAddr = target
					if childVal.IsZero() {
						prep.Value = s.Word{}
					} else {
						prep.Value = childVal.Bytes32()
					}
				}
				prep.CodeHash = codeHash
				prep.CodeLen = codeSize
				prep.Code = fastCode
				prep.ExtraGas = extraGas
				prep.ForwardedGas = fwd
				prep.HintLen = codeSize
				prep.HintState = 1
				return
			}
		}
		var dp s.DirectCallPrep
		if req.TryDirect {
			dp = h.PrepareDirectCall(s.DirectCallReq{
				To:            req.To,
				CodeAddress:   req.CodeAddress,
				Value:         req.Value,
				Gas:           fwd,
				Kind:          req.Kind,
				Static:        req.Static,
				HasHashedExec: req.HasHashedExec,
			})
		}
		*prep = s.FastCallPrep{
			DirectCallPrep: dp,
			ExtraGas:       extraGas,
			ForwardedGas:   fwd,
			EffCodeAddr:    req.CodeAddress,
			HintLen:        codeSize,
			HintState:      1,
		}
		return
	}
	effCodeAddr := req.CodeAddress
	delegated := false
	hasDelegate := false
	var delegateAddr s.Address
	if req.PragueDelegation {
		var raw23 []byte
		if hintState == 2 {
			raw23 = code23[:]
		} else if hintState == 0 {
			if db.GetCodeSize(target) == 23 {
				raw23 = db.GetCode(target)
			}
		}
		if len(raw23) == 23 && raw23[0] == 0xef && raw23[1] == 0x01 && raw23[2] == 0x00 {
			copy(delegateAddr[:], raw23[3:23])
			delWarm := db.GuillotineWarmAddress(common.Address(delegateAddr))
			dcost := req.ColdDelegateCost
			if delWarm {
				dcost = req.WarmDelegateCost
			}
			if extraGas > ^uint64(0)-dcost {
				extraGas = ^uint64(0)
			} else {
				extraGas += dcost
			}
			hasDelegate = true
			if delegateAddr != effCodeAddr {
				delegated = true
				effCodeAddr = delegateAddr
			}
		}
	}
	if extraGas > req.AvailableGas {
		*prep = s.FastCallPrep{OOG: true, ExtraGas: extraGas}
		return
	}
	rem := req.AvailableGas - extraGas
	maxFwd := rem - rem/64
	fwd := req.RequestedGas
	if fwd > maxFwd {
		fwd = maxFwd
	}
	var dp s.DirectCallPrep
	if req.TryDirect {
		dp = h.PrepareDirectCall(s.DirectCallReq{
			To:            req.To,
			CodeAddress:   effCodeAddr,
			Value:         req.Value,
			Gas:           fwd,
			Kind:          req.Kind,
			Static:        req.Static,
			Delegated:     delegated,
			HasHashedExec: req.HasHashedExec,
		})
	}
	*prep = s.FastCallPrep{
		DirectCallPrep: dp,
		ExtraGas:       extraGas,
		ForwardedGas:   fwd,
		Delegated:      delegated,
		EffCodeAddr:    effCodeAddr,
		HasDelegate:    hasDelegate,
		DelegateAddr:   delegateAddr,
		HintLen:        codeSize,
		HintCode23:     code23,
		HintState:      hintState,
	}
}

func (h *stateHost) AllowsBorrowedInput() bool {
	return h.e.Config.Tracer == nil
}

func (h *stateHost) AllowsDirectCall() bool {
	return h.e.Config.Tracer == nil
}

func (h *stateHost) DirectDepth() int {
	return len(h.directFrames)
}

func (h *stateHost) PrepareDirectCall(req s.DirectCallReq) s.DirectCallPrep {
	e := h.e
	if e.Config.Tracer != nil || req.Kind > 2 || len(h.directFrames) >= 64 || e.depth > int(params.CallCreateDepth) {
		return s.DirectCallPrep{}
	}
	db := h.db
	caller := h.addr
	target := req.To
	if req.Kind != 0 {
		target = req.CodeAddress
	}
	if !req.Delegated {
		if h.isPrecompile(target) {
			return s.DirectCallPrep{}
		}
	}
	var (
		code            []byte
		codeLen         int
		codeHash        common.Hash
		hasCodeHash     bool
		fetchAddr       = target
		jLen, revLen    int
		childCaller     common.Address
		childAddr       common.Address
		childVal        uint256.Int
		childStatic     = e.readOnly
		childAddrExists = h.addrExists
	)
	resolveHashed := func(addr common.Address, delegated bool) ([]byte, int, common.Hash, bool, common.Address) {
		fa := addr
		if req.HasHashedExec && db.Witness() == nil {
			ch := db.GetCodeHash(fa)
			if ch == (common.Hash{}) || ch == types.EmptyCodeHash {
				return nil, 0, common.Hash{}, false, fa
			}
			if h.codeMeta != nil {
				hw := (*[4]uint64)(unsafe.Pointer(&ch))
				if cm := &h.codeMeta[ch[0]]; cm.h0 == hw[0] && cm.h1 == hw[1] && cm.h2 == hw[2] && cm.h3 == hw[3] && cm.size > 0 {
					return nil, int(cm.size), ch, true, fa
				}
			}
			raw := db.GetCode(fa)
			if !delegated && e.chainRules.IsPrague && len(raw) == 23 {
				if delTarget, ok := types.ParseDelegation(raw); ok {
					fa = delTarget
					ch = db.GetCodeHash(fa)
					if ch == (common.Hash{}) || ch == types.EmptyCodeHash {
						return nil, 0, common.Hash{}, false, fa
					}
					if h.codeMeta != nil {
						hw := (*[4]uint64)(unsafe.Pointer(&ch))
						if cm := &h.codeMeta[ch[0]]; cm.h0 == hw[0] && cm.h1 == hw[1] && cm.h2 == hw[2] && cm.h3 == hw[3] && cm.size > 0 {
							return nil, int(cm.size), ch, true, fa
						}
					}
					raw = db.GetCode(fa)
				}
			}
			n := len(raw)
			if n == 0 {
				return nil, 0, common.Hash{}, false, fa
			}
			if h.codeMeta != nil && n != 23 {
				hw := (*[4]uint64)(unsafe.Pointer(&ch))
				h.codeMeta[ch[0]] = codeHashMeta{h0: hw[0], h1: hw[1], h2: hw[2], h3: hw[3], size: uint32(n)}
			}
			return raw, n, ch, true, fa
		}
		var raw []byte
		if delegated {
			raw = db.GetCode(fa)
		} else {
			raw = db.GetCode(fa)
			if e.chainRules.IsPrague && len(raw) == 23 {
				if delTarget, ok := types.ParseDelegation(raw); ok {
					fa = delTarget
					raw = db.GetCode(fa)
				}
			}
		}
		if len(raw) == 0 {
			return nil, 0, common.Hash{}, false, fa
		}
		if req.HasHashedExec {
			if ch := db.GetCodeHash(fa); ch != (common.Hash{}) && ch != types.EmptyCodeHash {
				return raw, len(raw), ch, true, fa
			}
		}
		return raw, len(raw), common.Hash{}, false, fa
	}
	switch req.Kind {
	case 0:
		if req.Static {
			fa := target
			if req.Delegated {
				fa = req.CodeAddress
			}
			code, codeLen, codeHash, hasCodeHash, fetchAddr = resolveHashed(fa, req.Delegated)
			if codeLen == 0 {
				return s.DirectCallPrep{}
			}
			jLen, revLen = db.GuillotineJournalMark()
			if req.Delegated || !hasCodeHash {
				db.AddBalance(target, zeroUint256, tracing.BalanceChangeTouchAccount)
			}
			childCaller = caller
			childAddr = target
			childStatic = true
			if !req.Delegated {
				childAddrExists = true
			} else {
				childAddrExists = db.Exist(target)
			}
		} else {
			valPtr := zeroUint256
			if req.Value != (s.Word{}) {
				h.tmpVal.SetBytes32(req.Value[:])
				if !h.tmpVal.IsZero() {
					valPtr = &h.tmpVal
				}
			}
			syscall := isSystemCall(caller)
			if !syscall && valPtr != zeroUint256 && !e.Context.CanTransfer(db, caller, valPtr) {
				return s.DirectCallPrep{}
			}
			if valPtr == zeroUint256 && !req.Delegated && (syscall || h.addrExists) && req.HasHashedExec && db.Witness() == nil {
				ch := db.GetCodeHash(target)
				hw := (*[4]uint64)(unsafe.Pointer(&ch))
				if (hw[0]|hw[1]|hw[2]|hw[3]) != 0 && !(hw[0] == emptyCodeHashWords[0] && hw[1] == emptyCodeHashWords[1] && hw[2] == emptyCodeHashWords[2] && hw[3] == emptyCodeHashWords[3]) && h.codeMeta != nil {
					if cm := &h.codeMeta[ch[0]]; cm.h0 == hw[0] && cm.h1 == hw[1] && cm.h2 == hw[2] && cm.h3 == hw[3] && cm.size > 0 {
						jLen, revLen = db.GuillotineJournalMark()
						code = nil
						codeLen = int(cm.size)
						codeHash = ch
						hasCodeHash = true
						fetchAddr = target
						childCaller = caller
						childAddr = target
						childAddrExists = true
						break
					}
				}
			}
			jLen, revLen = db.GuillotineJournalMark()
			var exist bool
			if req.Delegated {
				exist = db.Exist(target)
			} else {
				exist, code = db.GuillotineExistAndCode(target)
			}
			if !exist {
				if e.chainRules.IsEIP158 && valPtr == zeroUint256 {
					return s.DirectCallPrep{Mode: 2}
				}
				db.CreateAccount(target)
			}
			if !syscall {
				e.Context.Transfer(db, caller, target, valPtr, &e.chainRules)
			}
			if req.Delegated {
				code, codeLen, codeHash, hasCodeHash, fetchAddr = resolveHashed(req.CodeAddress, true)
			} else {
				fetchAddr = target
				if e.chainRules.IsPrague && len(code) == 23 {
					if delegTarget, ok := types.ParseDelegation(code); ok {
						fetchAddr = delegTarget
						code = db.GetCode(delegTarget)
					}
				}
				codeLen = len(code)
				if codeLen > 0 && req.HasHashedExec {
					if ch := db.GetCodeHash(fetchAddr); ch != (common.Hash{}) && ch != types.EmptyCodeHash {
						codeHash = ch
						hasCodeHash = true
						if h.codeMeta != nil && codeLen != 23 {
							hw := (*[4]uint64)(unsafe.Pointer(&ch))
							h.codeMeta[ch[0]] = codeHashMeta{h0: hw[0], h1: hw[1], h2: hw[2], h3: hw[3], size: uint32(codeLen)}
						}
					}
				}
			}
			if codeLen == 0 {
				return s.DirectCallPrep{Mode: 2}
			}
			childCaller = caller
			childAddr = target
			childAddrExists = true
			if valPtr != zeroUint256 {
				childVal = *valPtr
			}
		}
	case 1:
		fa := target
		if req.Delegated {
			fa = req.CodeAddress
		}
		code, codeLen, codeHash, hasCodeHash, fetchAddr = resolveHashed(fa, req.Delegated)
		if codeLen == 0 {
			return s.DirectCallPrep{}
		}
		jLen, revLen = db.GuillotineJournalMark()
		childCaller = h.caller
		childAddr = caller
		childVal = h.val
	case 2:
		valPtr := zeroUint256
		if req.Value != (s.Word{}) {
			h.tmpVal.SetBytes(req.Value[:])
			if !h.tmpVal.IsZero() {
				valPtr = &h.tmpVal
			}
		}
		if !e.Context.CanTransfer(db, caller, valPtr) {
			return s.DirectCallPrep{}
		}
		fa := target
		if req.Delegated {
			fa = req.CodeAddress
		}
		code, codeLen, codeHash, hasCodeHash, fetchAddr = resolveHashed(fa, req.Delegated)
		if codeLen == 0 {
			return s.DirectCallPrep{}
		}
		jLen, revLen = db.GuillotineJournalMark()
		childCaller = caller
		childAddr = caller
		if valPtr != zeroUint256 {
			childVal = *valPtr
		}
	default:
		return s.DirectCallPrep{}
	}
	h.ensureDirectFrames()
	h.directFrames = append(h.directFrames, directFrame{
		prevCaller:     h.caller,
		prevAddr:       h.addr,
		prevVal:        h.val,
		jLen:           jLen,
		revLen:         revLen,
		prevReadOnly:   e.readOnly,
		prevAddrExists: h.addrExists,
	})
	e.depth++
	e.readOnly = childStatic
	h.caller = childCaller
	h.addr = childAddr
	h.val = childVal
	h.addrExists = childAddrExists
	codeAddr := childAddr
	if req.Delegated {
		codeAddr = req.CodeAddress
	}
	return s.DirectCallPrep{
		Mode:        1,
		Static:      childStatic,
		HasCodeHash: hasCodeHash,
		Sender:      childCaller,
		Recipient:   childAddr,
		CodeAddress: codeAddr,
		FetchAddr:   fetchAddr,
		Value:       childVal.Bytes32(),
		CodeHash:    codeHash,
		CodeLen:     codeLen,
		Code:        code,
	}
}

func (h *stateHost) PrepareDirectCreate(req s.DirectCreateReq) s.DirectCreatePrep {
	e := h.e
	if e.Config.Tracer != nil || e.readOnly || e.chainRules.IsAmsterdam || !e.chainRules.IsCancun || !e.chainRules.IsLondon || !e.chainRules.IsHomestead || !e.chainRules.IsEIP158 || !e.chainRules.IsEIP2929 ||
		len(h.directFrames) >= 64 || e.depth > int(params.CallCreateDepth) || len(req.InitCode) == 0 {
		return s.DirectCreatePrep{}
	}
	db := h.db
	caller := h.addr
	valPtr := zeroUint256
	if req.Value != (s.Word{}) {
		h.tmpVal.SetBytes32(req.Value[:])
		if !h.tmpVal.IsZero() {
			valPtr = &h.tmpVal
		}
	}
	if !e.Context.CanTransfer(db, caller, valPtr) {
		return s.DirectCreatePrep{}
	}
	nonce := db.GetNonce(caller)
	if nonce+1 < nonce {
		return s.DirectCreatePrep{}
	}
	var contractAddr common.Address
	if req.Kind == 4 {
		inithash := crypto.Keccak256Hash(req.InitCode)
		contractAddr = crypto.CreateAddress2(caller, req.Salt, inithash[:])
	} else {
		contractAddr = crypto.CreateAddress(caller, nonce)
	}
	db.SetNonce(caller, nonce+1, tracing.NonceChangeContractCreator)
	db.AddAddressToAccessList(contractAddr)
	contractHash := db.GetCodeHash(contractAddr)
	if db.GetNonce(contractAddr) != 0 || (contractHash != (common.Hash{}) && contractHash != types.EmptyCodeHash) {
		return s.DirectCreatePrep{Mode: 4}
	}
	jLen, revLen := db.GuillotineJournalMark()
	if !db.Exist(contractAddr) {
		db.CreateAccount(contractAddr)
	}
	db.CreateContract(contractAddr)
	db.SetNonce(contractAddr, 1, tracing.NonceChangeNewContract)
	e.Context.Transfer(db, caller, contractAddr, valPtr, &e.chainRules)
	h.ensureDirectFrames()
	h.directFrames = append(h.directFrames, directFrame{
		prevCaller:     h.caller,
		prevAddr:       h.addr,
		prevVal:        h.val,
		jLen:           jLen,
		revLen:         revLen,
		prevReadOnly:   e.readOnly,
		prevAddrExists: h.addrExists,
	})
	e.depth++
	e.readOnly = false
	h.caller = caller
	h.addr = contractAddr
	h.addrExists = true
	if valPtr != zeroUint256 {
		h.val = *valPtr
	} else {
		h.val.Clear()
	}
	return s.DirectCreatePrep{
		Mode:      1,
		Sender:    caller,
		Recipient: contractAddr,
		Value:     req.Value,
	}
}

func (h *stateHost) FinishDirectCreate(code []byte) {
	if len(code) > 0 {
		owned := make([]byte, len(code))
		copy(owned, code)
		h.db.SetCode(h.addr, owned, tracing.CodeChangeContractCreation)
	}
	h.CommitDirect(1)
}

func (h *stateHost) CommitDirect(n int) {
	if n <= 0 {
		return
	}
	cur := len(h.directFrames)
	idx := cur - n
	f := &h.directFrames[idx]
	h.caller = f.prevCaller
	h.addr = f.prevAddr
	h.val = f.prevVal
	h.e.readOnly = f.prevReadOnly
	h.addrExists = f.prevAddrExists
	h.e.depth -= n
	h.e.frameTrace.RecordNested(uint64(n))
	h.directFrames = h.directFrames[:idx]
}

func (h *stateHost) RevertDirect(innerCommits int) {
	total := innerCommits + 1
	cur := len(h.directFrames)
	idx := cur - total
	f := &h.directFrames[idx]
	h.db.GuillotineRevertMark(f.jLen, f.revLen)
	h.caller = f.prevCaller
	h.addr = f.prevAddr
	h.val = f.prevVal
	h.e.readOnly = f.prevReadOnly
	h.addrExists = f.prevAddrExists
	h.e.depth -= total
	h.e.frameTrace.RecordNested(uint64(total))
	h.directFrames = h.directFrames[:idx]
}

func (h *stateHost) UnwindDirect(baseDepth int) {
	cur := len(h.directFrames)
	if cur <= baseDepth {
		return
	}
	f := &h.directFrames[baseDepth]
	h.db.GuillotineRevertMark(f.jLen, f.revLen)
	h.caller = f.prevCaller
	h.addr = f.prevAddr
	h.val = f.prevVal
	h.e.readOnly = f.prevReadOnly
	h.addrExists = f.prevAddrExists
	h.e.depth -= cur - baseDepth
	h.directFrames = h.directFrames[:baseDepth]
}

func (h *stateHost) WarmWithCodeHint(a s.Address) (bool, int, [23]byte, uint8) {
	return h.db.GuillotineWarmWithCodeHint(a)
}

func (h *stateHost) ReadSlot(a s.Address, k s.Word) (orig, cur s.Word, warm, ok bool) {
	return h.db.GuillotineReadSlot(a, k)
}

func (h *stateHost) Publish(a s.Address, changes []s.Change) bool {
	if h.e.readOnly {
		return false
	}
	if unsafe.Sizeof(state.GuillotineChange{}) != unsafe.Sizeof(s.Change{}) {
		panic("writeback change layout mismatch")
	}
	batch := unsafe.Slice((*state.GuillotineChange)(unsafe.Pointer(unsafe.SliceData(changes))), len(changes))
	return h.db.GuillotinePublish(a, batch)
}

func (h *stateHost) PublishLogs(recs []s.LogRecord, data []byte) {
	d := h.e.StateDB
	blockNum := h.e.Context.BlockNumber.Uint64()
	totalTopics := 0
	for i := range recs {
		totalTopics += int(recs[i].TopicCount)
	}
	var topicBuf []common.Hash
	if totalTopics > 0 {
		topicBuf = make([]common.Hash, totalTopics)
	}
	var dataBuf []byte
	if len(data) > 0 {
		dataBuf = make([]byte, len(data))
		copy(dataBuf, data)
	}
	logs := make([]types.Log, len(recs))
	tOff := 0
	for i := range recs {
		r := &recs[i]
		tc := int(r.TopicCount)
		var topics []common.Hash
		if tc > 0 {
			topics = topicBuf[tOff : tOff+tc : tOff+tc]
			for j := 0; j < tc; j++ {
				topics[j] = r.Topics[j]
			}
			tOff += tc
		}
		var logData []byte
		if r.DataLen > 0 {
			off := int(r.DataOff)
			end := off + int(r.DataLen)
			logData = dataBuf[off:end:end]
		}
		logs[i] = types.Log{
			Address:     r.Addr,
			Topics:      topics,
			Data:        logData,
			BlockNumber: blockNum,
		}
		d.AddLog(&logs[i])
	}
}
