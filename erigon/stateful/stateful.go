package vm

import (
	"errors"
	"fmt"
	"sync/atomic"
	"unsafe"

	"github.com/erigontech/erigon/common"
	"github.com/erigontech/erigon/common/crypto"
	"github.com/erigontech/erigon/common/dbg"
	"github.com/erigontech/erigon/common/hexutil"
	"github.com/erigontech/erigon/execution/protocol/mdgas"
	"github.com/erigontech/erigon/execution/protocol/params"
	"github.com/erigontech/erigon/execution/state"
	"github.com/erigontech/erigon/execution/tracing"
	"github.com/erigontech/erigon/execution/types"
	"github.com/erigontech/erigon/execution/types/accounts"
	s "github.com/erigontech/erigon/execution/vm/stateful"
	"github.com/holiman/uint256"
)

var (
	errEvmcUndefined    = errors.New("EVMC undefined instruction")
	errEvmcHalt         = errors.New("EVMC exceptional halt")
	errWritebackFailure = errors.New("writeback failure")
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
	prevCaller   accounts.Address
	prevAddr     accounts.Address
	prevVal      uint256.Int
	jLen, revLen int
	codeLen      int
	gas          uint64
	depth        int
	prevReadOnly bool
}

type stateHost struct {
	e            *EVM
	caller       accounts.Address
	addr         accounts.Address
	val          uint256.Int
	lastKeyWord  s.Word
	lastKey      accounts.StorageKey
	hasLastKey   bool
	directFrames []directFrame
	directSlot   int32
	directPeak   int32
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
	peak := h.directPeak
	h.directSlot = -1
	h.directPeak = 0
	h.directFrames = nil
	if peak > 0 {
		clear(directPool[slot].frames[:peak])
	}
	atomic.StoreUint32(&directPool[slot].inUse, 0)
}

func mustState[T any](v T, err error) T { checkState(err); return v }
func checkState(err error) {
	if err != nil {
		panic(err)
	}
}
func word256(v uint256.Int) s.Word { return v.Bytes32() }

func (h *stateHost) Query(op int, addr, beneficiary s.Address, key, v s.Word, n uint64, data []byte, topics []s.Word) (out s.Word, num uint64) {
	e := h.e
	d := e.IntraBlockState()
	switch op {
	case s.Exists:
		a := accounts.InternAddress(addr)
		num = s.Bool(!mustState(d.Empty(a)))
	case s.Get:
		a := accounts.InternAddress(addr)
		k := accounts.InternKey(key)
		out = word256(mustState(d.GetState(a, k)))
	case s.Set:
		a := accounts.InternAddress(addr)
		k := accounts.InternKey(key)
		current := word256(mustState(d.GetState(a, k)))
		orig := word256(mustState(d.GetCommittedState(a, k)))
		num = s.Storage(orig, current, v)
		if current != v {
			var next uint256.Int
			next.SetBytes32(v[:])
			checkState(d.SetState(a, k, next))
		}
	case s.Balance:
		a := accounts.InternAddress(addr)
		out = word256(mustState(d.GetBalance(a)))
	case s.Size:
		a := accounts.InternAddress(addr)
		num = uint64(mustState(d.GetCodeSize(a)))
	case s.Hash:
		a := accounts.InternAddress(addr)
		if !mustState(d.Empty(a)) {
			out = mustState(d.GetCodeHash(a)).Value()
		}
	case s.Copy:
		a := accounts.InternAddress(addr)
		code := mustState(d.GetCode(a))
		if n < uint64(len(code)) {
			num = uint64(copy(data, code[n:]))
		}
	case s.Destroy:
		a := accounts.InternAddress(addr)
		b := accounts.InternAddress(beneficiary)
		num = s.Bool(!mustState(d.HasSelfdestructed(a)))
		bal := mustState(d.GetBalance(a))
		fresh := mustState(d.IsNewContract(a))
		if a != b || fresh {
			checkState(d.SubBalance(a, bal, tracing.BalanceDecreaseSelfdestruct))
		}
		if a != b {
			checkState(d.AddBalance(b, bal, tracing.BalanceIncreaseSelfdestruct))
		}
		if fresh {
			mustState(d.Selfdestruct(a, false))
		}
	case s.Blockhash:
		if n < e.Context.BlockNumber && e.Context.BlockNumber-n <= 256 {
			out = mustState(e.Context.GetHash(n))
		}
	case s.Log:
		if !e.config.NoReceipts {
			log := d.AllocLog(addr, len(topics), len(data))
			log.BlockNumber = hexutil.Uint64(e.Context.BlockNumber)
			for i, t := range topics {
				log.Topics[i] = t
			}
			copy(log.Data, data)
			d.NotifyLog(log)
		}
	case s.Warm:
		a := accounts.InternAddress(addr)
		num = s.Bool(!d.AddAddressToAccessList(a))
	case s.Slot:
		a := accounts.InternAddress(addr)
		k := accounts.InternKey(key)
		_, added := d.AddSlotToAccessList(a, k)
		num = s.Bool(!added)
	case s.Tload:
		a := accounts.InternAddress(addr)
		k := accounts.InternKey(key)
		out = word256(d.GetTransientState(a, k))
	case s.Tstore:
		a := accounts.InternAddress(addr)
		k := accounts.InternKey(key)
		var next uint256.Int
		next.SetBytes32(v[:])
		d.SetTransientState(a, k, next)
	default:
		panic("unrecognized EVMC operation")
	}
	return
}

func (h *stateHost) Call(m s.Message) (r s.Result) {
	e := h.e
	budget := mdgas.MdGas{Execution: m.Gas}
	var value uint256.Int
	if m.Value != (s.Word{}) {
		value.SetBytes32(m.Value[:])
	}
	var dest accounts.Address
	if m.Kind == 0 {
		dest = accounts.InternAddress(m.To)
	} else if m.Kind < 3 {
		dest = accounts.InternAddress(m.CodeAddress)
	}
	var err error
	var created accounts.Address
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
			r.Output, budget, _, err = e.StaticCall(h.addr, dest, m.Input, budget)
		} else {
			r.Output, budget, _, err = e.Call(h.addr, dest, m.Input, budget, value, false)
		}
	case 1:
		r.Output, budget, _, err = e.DelegateCall(h.addr, h.caller, dest, m.Input, h.val, budget)
	case 2:
		r.Output, budget, _, err = e.CallCode(h.addr, dest, m.Input, budget, value)
	case 3, 4:
		var salt *uint256.Int
		if m.Kind == 4 {
			var saltVal uint256.Int
			saltVal.SetBytes32(m.Salt[:])
			salt = &saltVal
		}
		r.Output, created, budget, _, err = e.Create(h.addr, m.Input, budget, value, salt, false)
	default:
		panic("unsupported child message")
	}
	if errors.Is(err, ErrIntraBlockStateFailed) {
		panic(err)
	}
	r.Left = budget.Execution
	if err == nil {
		r.Refund = e.frameRefund
		if m.Kind >= 3 {
			r.Created = created.Value()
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

func blobHashView(hashes []common.Hash) []s.Word {
	if len(hashes) == 0 {
		return nil
	}
	if unsafe.Sizeof(common.Hash{}) != unsafe.Sizeof(s.Word{}) {
		panic("hash size mismatch")
	}
	return unsafe.Slice((*s.Word)(unsafe.Pointer(unsafe.SliceData(hashes))), len(hashes))
}

func (e *EVM) Run(c Contract, gas mdgas.MdGas, input []byte, readOnly bool) (out []byte, left mdgas.MdGas, used mdgas.MdGasUsage, err error) {
	depth := e.depth
	e.frameTrace.Dispatch(depth)
	var r s.Result
	if !s.Replacement {
		out, left, used, err = e.runStock(c, gas, input, readOnly)
		r.Left = left.Execution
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
		tr := e.config.Tracer
		if depth == 0 {
			if !e.chainRules.IsCancun || e.chainRules.IsAmsterdam || len(e.config.ExtraEips) != 0 || e.config.NoRecursion || dbg.TraceDynamicGas || dbg.TraceInstructions && e.intraBlockState.Trace() || tr != nil && (tr.HasOpcodeHook() || tr.HasGasChangeHook() || tr.HasFaultHook()) {
				panic("unsupported fork or trace configuration")
			}
			if tr != nil && (tr.OnStorageChange != nil || tr.OnBalanceChange != nil || tr.OnNonceChange != nil || tr.OnNonceChangeV2 != nil || tr.OnCodeChange != nil || tr.OnCodeChangeV2 != nil) || e.IntraBlockState().GuillotineObservesStorage() || dbg.TraceTransactionIO {
				panic("unsupported state hooks")
			}
		}
		db := e.IntraBlockState()
		jLen, revLen := db.GuillotineJournalMark()
		prev := e.readOnly
		e.readOnly = prev || readOnly
		e.returnData = nil
		e.depth++
		h := &e.host
		prevCaller := h.caller
		prevAddr := h.addr
		prevVal := h.val
		h.e = e
		h.caller = c.Caller()
		h.addr = c.Address()
		h.val = c.Value()
		ownPool := depth == 0
		ownStack := depth == 0 && e.workerHosts == nil
		if ownPool {
			h.directFrames = nil
			h.directSlot = -1
			h.directPeak = 0
		}
		if ownStack {
			e.workerHosts = s.AcquireHostStackFor(uintptr(unsafe.Pointer(e)))
		}
		defer func() {
			if ownPool && h.directSlot >= 0 {
				h.releaseDirectPool()
			}
			if ownStack && e.workerHosts != nil && !(e.workerHosts.Cancelled && db.GuillotineIsVersioned()) {
				s.ReleaseHostStack(e.workerHosts)
				e.workerHosts = nil
			}
			h.caller = prevCaller
			h.addr = prevAddr
			h.val = prevVal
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
		toRaw := c.Address().Value()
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
			From:         c.Caller().Value(),
			To:           toRaw,
			CodeAddress:  codeAddr,
			Value:        valWord,
			Gas:          gas.Execution,
			Static:       e.readOnly,
			BorrowOutput: depth > 0 && tr == nil,
			Depth:        depth,
			Input:        input,
		}
		if depth == 0 && tr == nil && e.txOutput != nil {
			m.OutputBuf = e.txOutput
			e.txOutput = nil
		}
		r = s.ExecuteLazy(h, hashes, depth > 0, &m, c.Code)
		left = gas
		left.Execution = r.Left
		out = r.Output
		err = frameError(r.Status)
		e.frameRefund = r.Refund
		if depth == 0 && r.Status == 0 {
			if r.Refund < 0 {
				checkState(e.intraBlockState.SubRefund(uint64(-r.Refund)))
			} else if r.Refund > 0 {
				e.intraBlockState.AddRefund(uint64(r.Refund))
			}
		}
	}
	e.frameTrace.Record(depth, gas.Execution, false, isSystemCall(c.Caller()), c.Address().Value(), r)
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
		Origin: e.Origin.Value(),
		Miner:  x.Coinbase.Value(),
		Number: x.BlockNumber,
		Time:   x.Time,
		Limit:  x.GasLimit,
		Base:   x.BaseFee.Bytes32(),
		Blob:   x.BlobBaseFee.Bytes32(),
		Chain:  e.chainRules.ChainID.Bytes32(),
		Price:  e.GasPrice.Bytes32(),
	}
	if x.PrevRanDao != nil {
		t.Random = *x.PrevRanDao
	}
	return t
}

func (h *stateHost) PrepareFastCall(req *s.FastCallReq, prep *s.FastCallPrep) {
	e := h.e
	db := e.IntraBlockState()
	dest := accounts.InternAddress(req.CodeAddress)
	warm, fastCode, fastOK, codeSize, code23, hintState := db.GuillotineWarmAndDirectCall(dest)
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
		if req.TryDirect && e.config.Tracer == nil && !e.config.RestoreState && !e.config.NoRecursion && !dbg.TraceTransactionIO && !e.abort.Load() &&
			req.Kind <= 2 && len(h.directFrames) < 64 && e.depth <= int(params.CallCreateDepth) &&
			(req.Value == (s.Word{}) || req.Kind == 1) {
			if _, isPre := e.precompiles[dest]; !isPre && !(req.Kind == 0 && !req.Static && isSystemCall(h.addr)) {
				db.MarkAddressAccess(dest, false)
				jLen, revLen := db.GuillotineJournalMark()
				caller := h.addr
				var (
					childCaller accounts.Address
					childAddr   accounts.Address
					childRaw    s.Address
					childVal    uint256.Int
					childStatic = e.readOnly
				)
				switch req.Kind {
				case 0:
					childCaller = caller
					childAddr = dest
					childRaw = req.CodeAddress
					if req.Static {
						childStatic = true
					}
				case 1:
					childCaller = h.caller
					childAddr = caller
					childRaw = caller.Value()
					childVal = h.val
				case 2:
					childCaller = caller
					childAddr = caller
					childRaw = caller.Value()
				}
				frameDepth := e.depth
				e.frameTrace.Dispatch(frameDepth)
				if cap(h.directFrames) == 0 {
					h.acquireDirectPool()
				}
				h.directFrames = append(h.directFrames, directFrame{
					prevCaller:   h.caller,
					prevAddr:     h.addr,
					prevVal:      h.val,
					jLen:         jLen,
					revLen:       revLen,
					codeLen:      fastCode.Len(),
					gas:          fwd,
					depth:        frameDepth,
					prevReadOnly: e.readOnly,
				})
				if int32(len(h.directFrames)) > h.directPeak {
					h.directPeak = int32(len(h.directFrames))
				}
				e.depth++
				e.readOnly = childStatic
				h.caller = childCaller
				h.addr = childAddr
				h.val = childVal
				prep.OOG = false
				prep.HasDelegate = false
				prep.Mode = 1
				prep.Static = childStatic
				prep.Sender = childCaller.Value()
				prep.Recipient = childRaw
				prep.CodeAddress = childRaw
				if childVal.IsZero() {
					prep.Value = s.Word{}
				} else {
					prep.Value = childVal.Bytes32()
				}
				prep.Code = fastCode.Bytes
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
			if mustState(db.GetCodeSize(dest)) == 23 {
				raw23 = mustState(db.GetCode(dest))
			}
		}
		if len(raw23) == 23 && raw23[0] == 0xef && raw23[1] == 0x01 && raw23[2] == 0x00 {
			copy(delegateAddr[:], raw23[3:23])
			delKey := accounts.InternAddress(delegateAddr)
			delWarm := !db.AddAddressToAccessList(delKey)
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
	return h.e.config.Tracer == nil
}

func (h *stateHost) AllowsDirectCall() bool {
	e := h.e
	return e.config.Tracer == nil && !e.config.RestoreState && !e.config.NoRecursion && !dbg.TraceTransactionIO
}

func (h *stateHost) DirectDepth() int {
	return len(h.directFrames)
}

func (h *stateHost) PrepareDirectCall(req s.DirectCallReq) s.DirectCallPrep {
	e := h.e
	if e.config.Tracer != nil || e.config.RestoreState || e.config.NoRecursion || dbg.TraceTransactionIO || e.abort.Load() ||
		req.Kind > 2 || len(h.directFrames) >= 64 || e.depth > int(params.CallCreateDepth) {
		return s.DirectCallPrep{}
	}
	targetRaw := req.To
	if req.Kind != 0 {
		targetRaw = req.CodeAddress
	}
	dest := accounts.InternAddress(targetRaw)
	if !req.Delegated {
		if _, isPre := e.precompiles[dest]; isPre {
			return s.DirectCallPrep{}
		}
	}
	db := e.IntraBlockState()
	caller := h.addr
	var (
		val         uint256.Int
		childCaller accounts.Address
		childAddr   accounts.Address
		childVal    uint256.Int
		childStatic = e.readOnly
		code        accounts.Code
		err         error
		jLen        int
		revLen      int
	)
	if !req.Delegated && req.Value == (s.Word{}) && (req.Kind == 0 || req.Kind == 1 || req.Kind == 2) {
		if fastCode, ok := db.GuillotineDirectCallCode(dest); ok {
			if req.Kind == 0 && !req.Static && isSystemCall(caller) && e.chainRules.IsAura {
				// System calls on AuRa must touch caller; use general path below.
			} else {
				code = fastCode
				jLen, revLen = db.GuillotineJournalMark()
				switch req.Kind {
				case 0:
					childCaller = caller
					childAddr = dest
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
				goto prepared
			}
		}
	}
	if req.Delegated {
		var codeKey accounts.Address
		if req.CodeAddress == targetRaw {
			codeKey = dest
		} else {
			codeKey = accounts.InternAddress(req.CodeAddress)
		}
		code, err = db.EvmcRawCode(codeKey)
	} else {
		code, err = db.ResolveCode(dest)
	}
	if err != nil {
		panic(fmt.Errorf("%w: %w", ErrIntraBlockStateFailed, err))
	}
	if code.Len() == 0 {
		return s.DirectCallPrep{}
	}
	if req.Kind == 0 && !req.Static || req.Kind == 2 {
		if req.Value != (s.Word{}) {
			val.SetBytes32(req.Value[:])
		}
		if !val.IsZero() {
			canTransfer, err := e.Context.CanTransfer(db, caller, val)
			if err != nil {
				panic(err)
			}
			if !canTransfer {
				return s.DirectCallPrep{}
			}
		}
	}
	db.MarkAddressAccess(dest, false)
	jLen, revLen = db.GuillotineJournalMark()
	switch req.Kind {
	case 0:
		if req.Static {
			if err := db.TouchAccount(dest); err != nil {
				db.GuillotineRevertMark(jLen, revLen)
				panic(fmt.Errorf("%w: %w", ErrIntraBlockStateFailed, err))
			}
			childCaller = caller
			childAddr = dest
			childStatic = true
		} else {
			exist := !req.Delegated && !db.GuillotineIsVersioned()
			if !exist {
				exist, err = db.Exist(dest)
				if err != nil {
					db.GuillotineRevertMark(jLen, revLen)
					panic(fmt.Errorf("%w: %w", ErrIntraBlockStateFailed, err))
				}
			}
			if !exist {
				if e.chainRules.IsEIP161Enabled() && val.IsZero() {
					return s.DirectCallPrep{Mode: 2}
				}
				if err := db.CreateAccount(dest, false); err != nil {
					db.GuillotineRevertMark(jLen, revLen)
					panic(fmt.Errorf("%w: %w", ErrIntraBlockStateFailed, err))
				}
			}
			syscall := isSystemCall(caller)
			if syscall && val.IsZero() {
				if e.chainRules.IsAura {
					if err := db.TouchAccount(caller); err != nil {
						db.GuillotineRevertMark(jLen, revLen)
						panic(fmt.Errorf("%w: %w", ErrIntraBlockStateFailed, err))
					}
				}
			} else {
				if err := e.Context.Transfer(db, caller, dest, val, false, e.chainRules); err != nil {
					db.GuillotineRevertMark(jLen, revLen)
					panic(fmt.Errorf("%w: %w", ErrIntraBlockStateFailed, err))
				}
			}
			childCaller = caller
			childAddr = dest
			childVal = val
		}
	case 1:
		childCaller = h.caller
		childAddr = caller
		childVal = h.val
	case 2:
		childCaller = caller
		childAddr = caller
		childVal = val
	default:
		return s.DirectCallPrep{}
	}
prepared:
	frameDepth := e.depth
	e.frameTrace.Dispatch(frameDepth)
	if cap(h.directFrames) == 0 {
		h.acquireDirectPool()
	}
	h.directFrames = append(h.directFrames, directFrame{
		prevCaller:   h.caller,
		prevAddr:     h.addr,
		prevVal:      h.val,
		jLen:         jLen,
		revLen:       revLen,
		codeLen:      code.Len(),
		gas:          req.Gas,
		depth:        frameDepth,
		prevReadOnly: e.readOnly,
	})
	if int32(len(h.directFrames)) > h.directPeak {
		h.directPeak = int32(len(h.directFrames))
	}
	e.depth++
	e.readOnly = childStatic
	h.caller = childCaller
	h.addr = childAddr
	recipRaw := childAddr.Value()
	h.val = childVal
	codeAddr := recipRaw
	if req.Delegated {
		codeAddr = req.CodeAddress
	}
	return s.DirectCallPrep{
		Mode:        1,
		Static:      childStatic,
		Sender:      childCaller.Value(),
		Recipient:   recipRaw,
		CodeAddress: codeAddr,
		Value:       word256(childVal),
		Code:        code.Bytes,
	}
}

func (h *stateHost) PrepareDirectCreate(req s.DirectCreateReq) s.DirectCreatePrep {
	e := h.e
	if e.config.Tracer != nil || e.config.RestoreState || e.config.NoRecursion || dbg.TraceTransactionIO || e.abort.Load() ||
		e.readOnly || e.chainRules.IsAmsterdam || !e.chainRules.IsCancun || !e.chainRules.IsLondon || !e.chainRules.IsHomestead || !e.chainRules.IsBerlin || !e.chainRules.IsEIP161Enabled() ||
		len(h.directFrames) >= 64 || e.depth > int(params.CallCreateDepth) || len(req.InitCode) == 0 {
		return s.DirectCreatePrep{}
	}
	db := e.IntraBlockState()
	caller := h.addr
	var val uint256.Int
	if req.Value != (s.Word{}) {
		val.SetBytes32(req.Value[:])
	}
	var (
		nonce        uint64
		contractRaw  s.Address
		contractAddr accounts.Address
		jLen, revLen int
		callerRaw    = caller.Value()
	)
	if n, balOK, fast := db.GuillotineDirectCreateCaller(caller, val); fast {
		if !val.IsZero() {
			canTransfer, err := e.Context.CanTransfer(db, caller, val)
			if err != nil {
				panic(err)
			}
			if !canTransfer {
				return s.DirectCreatePrep{}
			}
		}
		if !balOK {
			return s.DirectCreatePrep{}
		}
		nonce = n
		if req.Kind == 4 {
			contractRaw = types.CreateAddress2(callerRaw, req.Salt, accounts.InternCodeHash(crypto.Keccak256Hash(req.InitCode)))
		} else {
			contractRaw = types.CreateAddress(callerRaw, nonce)
		}
		contractAddr = accounts.InternAddress(contractRaw)
		var status uint8
		var needTransfer bool
		var err error
		jLen, revLen, status, needTransfer, err = db.GuillotineDirectCreateSetup(caller, nonce, contractAddr, val, isSystemCall(caller))
		if err != nil {
			panic(fmt.Errorf("%w: %w", ErrIntraBlockStateFailed, err))
		}
		if status == 4 {
			return s.DirectCreatePrep{Mode: 4}
		}
		if needTransfer {
			if err := e.Context.Transfer(db, caller, contractAddr, val, false, e.chainRules); err != nil {
				db.GuillotineRevertMark(jLen, revLen)
				panic(fmt.Errorf("%w: %w", ErrIntraBlockStateFailed, err))
			}
		}
	} else {
		canTransfer, err := e.Context.CanTransfer(db, caller, val)
		if err != nil {
			panic(err)
		}
		if !canTransfer {
			return s.DirectCreatePrep{}
		}
		nonce, err = db.GetNonce(caller)
		if err != nil {
			panic(fmt.Errorf("%w: %w", ErrIntraBlockStateFailed, err))
		}
		if nonce+1 < nonce {
			return s.DirectCreatePrep{}
		}
		if req.Kind == 4 {
			contractRaw = types.CreateAddress2(callerRaw, req.Salt, accounts.InternCodeHash(crypto.Keccak256Hash(req.InitCode)))
		} else {
			contractRaw = types.CreateAddress(callerRaw, nonce)
		}
		contractAddr = accounts.InternAddress(contractRaw)
		if err := db.SetNonce(caller, nonce+1, tracing.NonceChangeContractCreator); err != nil {
			panic(fmt.Errorf("%w: %w", ErrIntraBlockStateFailed, err))
		}
		db.AddAddressToAccessList(contractAddr)
		db.MarkAddressAccess(contractAddr, false)
		collision, err := e.hasCreateCollision(contractAddr)
		if err != nil {
			panic(fmt.Errorf("%w: %w", ErrIntraBlockStateFailed, err))
		}
		if collision {
			return s.DirectCreatePrep{Mode: 4}
		}
		jLen, revLen = db.GuillotineJournalMark()
		if err := db.CreateAccount(contractAddr, true); err != nil {
			db.GuillotineRevertMark(jLen, revLen)
			panic(fmt.Errorf("%w: %w", ErrIntraBlockStateFailed, err))
		}
		if err := db.SetNonce(contractAddr, 1, tracing.NonceChangeNewContract); err != nil {
			db.GuillotineRevertMark(jLen, revLen)
			panic(fmt.Errorf("%w: %w", ErrIntraBlockStateFailed, err))
		}
		if err := e.Context.Transfer(db, caller, contractAddr, val, false, e.chainRules); err != nil {
			db.GuillotineRevertMark(jLen, revLen)
			panic(fmt.Errorf("%w: %w", ErrIntraBlockStateFailed, err))
		}
	}
	frameDepth := e.depth
	e.frameTrace.Dispatch(frameDepth)
	if cap(h.directFrames) == 0 {
		h.acquireDirectPool()
	}
	h.directFrames = append(h.directFrames, directFrame{
		prevCaller:   h.caller,
		prevAddr:     h.addr,
		prevVal:      h.val,
		jLen:         jLen,
		revLen:       revLen,
		codeLen:      len(req.InitCode),
		gas:          req.Gas,
		depth:        frameDepth,
		prevReadOnly: e.readOnly,
	})
	if int32(len(h.directFrames)) > h.directPeak {
		h.directPeak = int32(len(h.directFrames))
	}
	e.depth++
	e.readOnly = false
	h.caller = caller
	h.addr = contractAddr
	h.val = val
	return s.DirectCreatePrep{
		Mode:      1,
		Sender:    callerRaw,
		Recipient: contractRaw,
		Value:     req.Value,
	}
}

func (h *stateHost) FinishDirectCreate(code []byte) {
	var owned []byte
	if len(code) > 0 {
		owned = make([]byte, len(code))
		copy(owned, code)
	}
	if err := h.e.IntraBlockState().SetCode(h.addr, owned, tracing.CodeChangeContractCreation); err != nil {
		panic(fmt.Errorf("%w: %w", ErrIntraBlockStateFailed, err))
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
	h.e.IntraBlockState().GuillotineRevertMark(f.jLen, f.revLen)
	h.caller = f.prevCaller
	h.addr = f.prevAddr
	h.val = f.prevVal
	h.e.readOnly = f.prevReadOnly
	h.e.depth -= total
	h.e.frameTrace.RecordNested(uint64(total))
	h.directFrames = h.directFrames[:idx]
}

func (h *stateHost) UnwindDirect(baseDepth int, stack *s.HostStack) {
	cur := len(h.directFrames)
	if cur <= baseDepth {
		return
	}
	if stack != nil && stack.Cancelled {
		for i := cur - 1; i >= baseDepth; i-- {
			f := &h.directFrames[i]
			stack.RecordAbortedFrame(f.codeLen, f.gas, f.depth)
		}
	}
	f := &h.directFrames[baseDepth]
	h.e.IntraBlockState().GuillotineRevertMark(f.jLen, f.revLen)
	h.caller = f.prevCaller
	h.addr = f.prevAddr
	h.val = f.prevVal
	h.e.readOnly = f.prevReadOnly
	h.e.depth -= cur - baseDepth
	h.directFrames = h.directFrames[:baseDepth]
}

func (h *stateHost) WarmWithCodeHint(addr s.Address) (bool, int, [23]byte, uint8) {
	return h.e.IntraBlockState().GuillotineWarmWithCodeHint(accounts.InternAddress(addr))
}

func (h *stateHost) ReadSlot(addr s.Address, key s.Word) (orig, cur s.Word, warm, ok bool) {
	a := h.addr
	if addr != a.Value() {
		a = accounts.InternAddress(addr)
	}
	var k accounts.StorageKey
	if h.hasLastKey && key == h.lastKeyWord {
		k = h.lastKey
	} else {
		k = accounts.InternKey(key)
		h.lastKeyWord = key
		h.lastKey = k
		h.hasLastKey = true
	}
	return h.e.IntraBlockState().GuillotineReadSlot(a, k)
}

func (h *stateHost) Publish(addr s.Address, changes []s.Change) bool {
	if h.e.readOnly {
		return false
	}
	if unsafe.Sizeof(state.GuillotineChange{}) != unsafe.Sizeof(s.Change{}) {
		panic("writeback change layout mismatch")
	}
	a := h.addr
	if addr != a.Value() {
		a = accounts.InternAddress(addr)
	}
	d := h.e.IntraBlockState()
	batch := unsafe.Slice((*state.GuillotineChange)(unsafe.Pointer(unsafe.SliceData(changes))), len(changes))
	return d.GuillotinePublishHint(a, batch, h.lastKeyWord, h.lastKey, h.hasLastKey)
}

func (h *stateHost) PublishLogs(recs []s.LogRecord, data []byte) {
	e := h.e
	if e.config.NoReceipts {
		return
	}
	d := e.IntraBlockState()
	blockNum := hexutil.Uint64(e.Context.BlockNumber)
	for i := range recs {
		r := &recs[i]
		tc := int(r.TopicCount)
		dlen := int(r.DataLen)
		log := d.AllocLog(r.Addr, tc, dlen)
		log.BlockNumber = blockNum
		for j := 0; j < tc; j++ {
			log.Topics[j] = r.Topics[j]
		}
		if dlen > 0 {
			off := int(r.DataOff)
			copy(log.Data, data[off:off+dlen])
		}
		d.NotifyLog(log)
	}
}

func (e *EVM) BeginFrameCount() {
	if e.workerHosts != nil {
		s.ReleaseHostStack(e.workerHosts)
		e.workerHosts = nil
	}
	e.frameTrace.BeginAttempt()
}
func (e *EVM) EndFrameCount() [3]uint64 { return e.frameTrace.EndAttempt() }
func PublishFrameCount(a [3]uint64)     { s.PublishAttempt(a) }

func (e *EVM) RecordDependencyAbort() {
	cancelled := e.workerHosts != nil && e.workerHosts.Cancelled
	if cancelled {
		v := e.intraBlockState.Version()
		e.workerHosts.Acknowledge(v.BlockNum, v.TxIndex, v.Incarnation, e.intraBlockState.DepTxIndex())
	}
	e.frameTrace.DependencyAbort(cancelled)
	if e.workerHosts != nil {
		s.ReleaseHostStack(e.workerHosts)
		e.workerHosts = nil
	}
}
