package vm

import (
	"errors"
	"math/big"
	"sync/atomic"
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

type directPoolSlot struct {
	inUse  uint32
	_      [60]byte
	frames [64]directFrame
}

var (
	directPool [directPoolSlots]directPoolSlot
)

type directFrame struct {
	prevCaller   common.Address
	prevAddr     common.Address
	prevVal      uint256.Int
	jLen, revLen int
	prevReadOnly bool
}

type stateHost struct {
	e            *EVM
	db           *state.StateDB
	caller       common.Address
	addr         common.Address
	val          uint256.Int
	tmpVal       uint256.Int
	directFrames []directFrame
	directSlot   int32
}

func (h *stateHost) acquireDirectPool() {
	if atomic.LoadUint32(&directPool[0].inUse) == 0 && atomic.CompareAndSwapUint32(&directPool[0].inUse, 0, 1) {
		h.directSlot = 0
		h.directFrames = directPool[0].frames[:0]
		return
	}
	h.acquireDirectPoolSlow()
}

//go:noinline
func (h *stateHost) acquireDirectPoolSlow() {
	start := uint64(uintptr(unsafe.Pointer(h)) >> 9)
	for i := uint64(0); i < 8; i++ {
		idx := 1 + ((start + i*17) % (directPoolSlots - 1))
		if atomic.LoadUint32(&directPool[idx].inUse) == 0 && atomic.CompareAndSwapUint32(&directPool[idx].inUse, 0, 1) {
			h.directSlot = int32(idx)
			h.directFrames = directPool[idx].frames[:0]
			return
		}
	}
	h.directFrames = make([]directFrame, 0, 8)
}

func (h *stateHost) releaseDirectPool() {
	slot := h.directSlot
	h.directSlot = -1
	h.directFrames = nil
	atomic.StoreUint32(&directPool[slot].inUse, 0)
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
		h.e = e
		h.db = db
		h.caller = c.Caller()
		h.addr = c.Address()
		if cv := c.Value(); cv != nil {
			h.val = *cv
		} else {
			h.val.Clear()
		}
		ownPool := depth == 0
		ownStack := depth == 0 && e.workerHosts == nil
		if ownPool {
			h.directFrames = nil
			h.directSlot = -1
		}
		if ownStack {
			e.workerHosts = s.AcquireHostStackFor(uintptr(unsafe.Pointer(e)))
		}
		defer func() {
			if ownPool && h.directSlot >= 0 {
				h.releaseDirectPool()
			}
			if ownStack && e.workerHosts != nil {
				s.ReleaseHostStack(e.workerHosts)
				e.workerHosts = nil
			}
			h.caller = prevCaller
			h.addr = prevAddr
			h.val = prevVal
			h.db = prevDB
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
		toRaw := c.Address()
		codeAddr := toRaw
		if e.evmcDelegate != nil {
			codeAddr = *e.evmcDelegate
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
	}
	e.frameTrace.Record(depth, gas, e.Config.BenchmarkPrefetch, c.IsSystemCall, c.Address(), r)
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
	warm, fastCode, fastOK, codeSize, code23, hintState := db.GuillotineWarmAndDirectCall(h.addr, target, needCallerExist)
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
		if req.TryDirect && e.Config.Tracer == nil && req.Kind <= 2 && len(h.directFrames) < 64 && e.depth <= int(params.CallCreateDepth) &&
			(req.Value == (s.Word{}) || req.Kind == 1) {
			if _, isPre := e.precompiles[target]; !isPre {
				jLen, revLen := db.GuillotineJournalMark()
				caller := h.addr
				var (
					childCaller common.Address
					childAddr   common.Address
					childVal    uint256.Int
					childStatic = e.readOnly
				)
				switch req.Kind {
				case 0:
					childCaller = caller
					childAddr = target
					if req.Static {
						childStatic = true
					}
				case 1:
					childCaller = h.caller
					childAddr = caller
					childVal = h.val
				case 2:
					childCaller = caller
					childAddr = caller
				}
				if cap(h.directFrames) == 0 {
					h.acquireDirectPool()
				}
				h.directFrames = append(h.directFrames, directFrame{
					prevCaller:   h.caller,
					prevAddr:     h.addr,
					prevVal:      h.val,
					jLen:         jLen,
					revLen:       revLen,
					prevReadOnly: e.readOnly,
				})
				e.depth++
				e.readOnly = childStatic
				h.caller = childCaller
				h.addr = childAddr
				h.val = childVal
				prep.OOG = false
				prep.HasDelegate = false
				prep.Mode = 1
				prep.Static = childStatic
				prep.Sender = childCaller
				prep.Recipient = childAddr
				prep.CodeAddress = childAddr
				if childVal.IsZero() {
					prep.Value = s.Word{}
				} else {
					prep.Value = childVal.Bytes32()
				}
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
				To:          req.To,
				CodeAddress: req.CodeAddress,
				Value:       req.Value,
				Gas:         fwd,
				Kind:        req.Kind,
				Static:      req.Static,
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
			To:          req.To,
			CodeAddress: effCodeAddr,
			Value:       req.Value,
			Gas:         fwd,
			Kind:        req.Kind,
			Static:      req.Static,
			Delegated:   delegated,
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
		if _, isPre := e.precompiles[target]; isPre {
			return s.DirectCallPrep{}
		}
	}
	var (
		code                 []byte
		jLen, revLen         int
		childCaller          common.Address
		childAddr            common.Address
		childVal             uint256.Int
		childStatic          = e.readOnly
	)
	switch req.Kind {
	case 0:
		if req.Static {
			if req.Delegated {
				code = db.GetCode(req.CodeAddress)
			} else {
				code = e.resolveCode(target)
			}
			if len(code) == 0 {
				return s.DirectCallPrep{}
			}
			jLen, revLen = db.GuillotineJournalMark()
			db.AddBalance(target, zeroUint256, tracing.BalanceChangeTouchAccount)
			childCaller = caller
			childAddr = target
			childStatic = true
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
				code = db.GetCode(req.CodeAddress)
			} else if e.chainRules.IsPrague && len(code) == 23 {
				if delegTarget, ok := types.ParseDelegation(code); ok {
					code = db.GetCode(delegTarget)
				}
			}
			if len(code) == 0 {
				return s.DirectCallPrep{Mode: 2}
			}
			childCaller = caller
			childAddr = target
			if valPtr != zeroUint256 {
				childVal = *valPtr
			}
		}
	case 1:
		if req.Delegated {
			code = db.GetCode(req.CodeAddress)
		} else {
			code = e.resolveCode(target)
		}
		if len(code) == 0 {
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
		if req.Delegated {
			code = db.GetCode(req.CodeAddress)
		} else {
			code = e.resolveCode(target)
		}
		if len(code) == 0 {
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
	if cap(h.directFrames) == 0 {
		h.acquireDirectPool()
	}
	h.directFrames = append(h.directFrames, directFrame{
		prevCaller:   h.caller,
		prevAddr:     h.addr,
		prevVal:      h.val,
		jLen:         jLen,
		revLen:       revLen,
		prevReadOnly: e.readOnly,
	})
	e.depth++
	e.readOnly = childStatic
	h.caller = childCaller
	h.addr = childAddr
	h.val = childVal
	codeAddr := childAddr
	if req.Delegated {
		codeAddr = req.CodeAddress
	}
	return s.DirectCallPrep{
		Mode:        1,
		Static:      childStatic,
		Sender:      childCaller,
		Recipient:   childAddr,
		CodeAddress: codeAddr,
		Value:       childVal.Bytes32(),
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
	if cap(h.directFrames) == 0 {
		h.acquireDirectPool()
	}
	h.directFrames = append(h.directFrames, directFrame{
		prevCaller:   h.caller,
		prevAddr:     h.addr,
		prevVal:      h.val,
		jLen:         jLen,
		revLen:       revLen,
		prevReadOnly: e.readOnly,
	})
	e.depth++
	e.readOnly = false
	h.caller = caller
	h.addr = contractAddr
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
