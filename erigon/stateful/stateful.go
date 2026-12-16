package vm

import (
	"errors"
	"fmt"
	"sync"
	"unique"
	"unsafe"

	"github.com/erigontech/erigon/common"
	"github.com/erigontech/erigon/common/crypto"
	"github.com/erigontech/erigon/common/dbg"
	"github.com/erigontech/erigon/common/hexutil"
	"github.com/erigontech/erigon/execution/chain"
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

const (
	stateHostPoolSlots = s.HostStackPoolSlots
	addrCacheSize      = 32
	addrCacheMask      = addrCacheSize - 1
	keyCacheSize       = 32
	keyCacheMask       = keyCacheSize - 1
	codeHashCacheSize  = 16
	codeHashCacheMask  = codeHashCacheSize - 1
)

var (
	stdPrecompilePrefixOK bool
	emptyCodeHash         accounts.CodeHash
	zeroCodeHash          accounts.CodeHash
	systemAddress         accounts.Address
	resolveJumpTable      func(*chain.Rules, Config) *JumpTable
)

func init() {
	resolveJumpTable = jumpTable
	emptyCodeHash = accounts.EmptyCodeHash
	zeroCodeHash = accounts.ZeroCodeHash
	systemAddress = params.SystemAddress
	for i := range stateHostPool {
		h := &stateHostPool[i].host
		h.stack = s.PooledHostStack(i)
		h.selfRoot = h
		h.txUndo.Init()
		s.BindPooledRootHost(i, h)
	}
	if len(forkSets[forkOsaka].contracts) == 0 {
		return
	}
	for i := range forkSets {
		for addr := range forkSets[i].contracts {
			if addr == (accounts.Address{}) || !isLowPrecompileRaw(addr.Value()) {
				return
			}
		}
	}
	stdPrecompilePrefixOK = true
}

func isLowPrecompilePtr(raw *s.Address) bool {
	p := (*[2]uint64)(unsafe.Pointer(raw))
	return (p[0]|p[1]) == 0 && raw[16] == 0 && raw[17] == 0 && raw[18] <= 1
}

func isLowPrecompileRaw(raw s.Address) bool {
	return isLowPrecompilePtr(&raw)
}

func isLowPrecompileRawPtr(raw *s.Address) bool {
	return isLowPrecompilePtr(raw)
}

func isLowPrecompileAddr(addr accounts.Address) bool {
	raw := s.Address(addr.Value())
	return isLowPrecompilePtr(&raw)
}

func isZeroWordPtr(w *s.Word) bool {
	p := (*[4]uint64)(unsafe.Pointer(w))
	return (p[0] | p[1] | p[2] | p[3]) == 0
}

func addrEqPtr(a, b *s.Address) bool {
	p := (*[2]uint64)(unsafe.Pointer(a))
	q := (*[2]uint64)(unsafe.Pointer(b))
	return (p[0]^q[0])|(p[1]^q[1]) == 0 &&
		*(*uint32)(unsafe.Add(unsafe.Pointer(a), 16)) == *(*uint32)(unsafe.Add(unsafe.Pointer(b), 16))
}

type addrCacheEntry struct {
	raw  s.Address
	addr accounts.Address
}

type keyCacheEntry struct {
	raw s.Word
	key accounts.StorageKey
}

type codeHashCacheEntry struct {
	raw  common.Hash
	hash accounts.CodeHash
}

type directFrame struct {
	prevCaller           accounts.Address
	prevAddr             accounts.Address
	prevAcct             state.GuillotineAccount
	prevAddrRaw          s.Address
	prevVal              uint256.Int
	jLen, revLen         int
	uAcc, uState         int
	codeLen              int
	gas                  uint64
	depth                int
	prevReadOnly         bool
	prevAddrMarkedNonRev bool
	prevValNonZero       bool
}

type stateHost struct {
	e                *EVM
	caller           accounts.Address
	addr             accounts.Address
	curAcct          state.GuillotineAccount
	stack            *s.HostStack
	selfRoot         s.RootHost
	addrRaw          s.Address
	val              uint256.Int
	frameRefund      int64
	delegateAddr     s.Address
	hasDelegate      bool
	addrMarkedNonRev bool
	valNonZero       bool
	txUndoActive     bool
	overflow         bool

	directLen  int32
	directPeak int32
	// Call-scoped reversible undo log (active only when depth-0 EVM.Call owns
	// the sole active snapshot in serial untraced non-RestoreState mode).
	txUndo state.GuillotineTxUndo
	// Persistent pure-function intern caches (immutable unique handles; never go stale).
	addrCache     [addrCacheSize]addrCacheEntry
	keyCache      [keyCacheSize]keyCacheEntry
	codeHashCache [codeHashCacheSize]codeHashCacheEntry
	// Inline direct call frame stack (matches HOST_MAX_INLINE_DEPTH == 64).
	frames [64]directFrame
}

type stateHostPoolSlot struct {
	host stateHost
	_    [64]byte
}

var (
	stateHostPool         [stateHostPoolSlots]stateHostPoolSlot
	stateHostOverflowPool = sync.Pool{
		New: func() any { return new(stateHost) },
	}
)

func (h *stateHost) needsRootCleanup() bool {
	return h.directPeak > 0 || !h.txUndo.IsClean() || h.hasDelegate || h.frameRefund != 0 || h.valNonZero || h.overflow
}

func (h *stateHost) activeUndo() *state.GuillotineTxUndo {
	if h.txUndoActive {

		return &h.txUndo
	}
	return nil
}

func (e *EVM) releaseHost() {
	h := e.host
	if h == nil {
		return
	}
	e.host = nil
	stack := h.stack
	overflow := h.overflow
	h.releaseFramesAndRefs()
	if overflow {
		h.stack = nil
		h.overflow = false
		stateHostOverflowPool.Put(h)
	}
	if stack != nil {
		s.ReleaseRootHostStack(stack)
	}
}
func (h *stateHost) releaseFramesAndRefs() {
	if peak := h.directPeak; peak > 0 {
		frames := h.frames[:peak]
		for i := range frames {
			f := &frames[i]
			f.prevCaller = accounts.Address{}
			f.prevAddr = accounts.Address{}
			f.prevAcct = state.GuillotineAccount{}
		}
		h.directPeak = 0
	}
	h.directLen = 0
	// A reverted root can have empty slices backed by overflow arrays.
	if !h.txUndo.IsClean() {
		h.txUndo.Clear()
	}
	h.txUndoActive = false

	h.e = nil
	h.caller = accounts.Address{}
	h.addr = accounts.Address{}
	h.curAcct = state.GuillotineAccount{}
	h.hasDelegate = false
	h.addrMarkedNonRev = false
	h.frameRefund = 0
	if h.valNonZero {
		h.val = uint256.Int{}
		h.valNonZero = false
	}
}

func (h *stateHost) internAddrPtr(raw *s.Address) accounts.Address {
	if addrEqPtr(raw, &h.addrRaw) {
		return h.addr
	}
	idx := (uint(raw[19]) ^ (uint(raw[18]) << 2)) & addrCacheMask
	e := &h.addrCache[idx]
	if e.addr != accounts.NilAddress && addrEqPtr(&e.raw, raw) {
		return e.addr
	}
	return h.internAddrSlow(raw, idx)
}

//go:noinline
func (h *stateHost) internAddrSlow(raw *s.Address, idx uint) accounts.Address {
	a := accounts.InternAddress(*raw)
	e := &h.addrCache[idx]
	e.raw = *raw
	e.addr = a
	return a
}

func (h *stateHost) internAddr(raw s.Address) accounts.Address {
	return h.internAddrPtr(&raw)
}

func (h *stateHost) internKeyPtr(raw *s.Word) accounts.StorageKey {
	p := (*[4]uint64)(unsafe.Pointer(raw))
	if (p[0] | p[1] | p[2] | p[3]) == 0 {
		return accounts.ZeroKey
	}
	idx := (uint(raw[31]) ^ uint(raw[0]) ^ (uint(raw[30]) << 1)) & keyCacheMask
	e := &h.keyCache[idx]
	q := (*[4]uint64)(unsafe.Pointer(&e.raw))
	if e.key != accounts.NilKey && (p[0]^q[0])|(p[1]^q[1])|(p[2]^q[2])|(p[3]^q[3]) == 0 {
		return e.key
	}
	return h.internKeySlow(raw, idx)
}

//go:noinline
func (h *stateHost) internKeySlow(raw *s.Word, idx uint) accounts.StorageKey {
	k := accounts.InternKey(*raw)
	e := &h.keyCache[idx]
	e.raw = *raw
	e.key = k
	return k
}

func (h *stateHost) internKey(raw s.Word) accounts.StorageKey {
	return h.internKeyPtr(&raw)
}

func (h *stateHost) internCodeHash(raw common.Hash) accounts.CodeHash {
	idx := (uint(raw[31]) ^ uint(raw[0])) & codeHashCacheMask
	e := &h.codeHashCache[idx]
	if e.hash != accounts.NilCodeHash && e.raw == raw {
		return e.hash
	}
	ch := accounts.InternCodeHash(raw)
	e.raw = raw
	e.hash = ch
	return ch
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
		a := h.internAddr(addr)
		num = s.Bool(!mustState(d.Empty(a)))
	case s.Get:
		a := h.internAddr(addr)
		k := h.internKey(key)
		out = word256(mustState(d.GetState(a, k)))
	case s.Set:
		a := h.internAddr(addr)
		k := h.internKey(key)
		current := word256(mustState(d.GetState(a, k)))
		orig := word256(mustState(d.GetCommittedState(a, k)))
		num = s.Storage(orig, current, v)
		if current != v {
			var next uint256.Int
			next.SetBytes32(v[:])
			checkState(d.SetState(a, k, next))
		}
	case s.Balance:
		a := h.internAddr(addr)
		out = word256(mustState(d.GetBalance(a)))
	case s.Size:
		a := h.internAddr(addr)
		num = uint64(mustState(d.GetCodeSize(a)))
	case s.Hash:
		a := h.internAddr(addr)
		if !mustState(d.Empty(a)) {
			out = mustState(d.GetCodeHash(a)).Value()
		}
	case s.Copy:
		a := h.internAddr(addr)
		code := mustState(d.GetCode(a))
		if n < uint64(len(code)) {
			num = uint64(copy(data, code[n:]))
		}
	case s.Destroy:
		a := h.internAddr(addr)
		b := h.internAddr(beneficiary)
		h.curAcct = state.GuillotineAccount{}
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
			log := d.GuillotineAllocLog(addr, len(topics), len(data), h.activeUndo())
			log.BlockNumber = hexutil.Uint64(e.Context.BlockNumber)
			for i, t := range topics {
				log.Topics[i] = t
			}
			copy(log.Data, data)
			d.NotifyLog(log)
		}
	case s.Warm:
		a := h.internAddr(addr)
		num = s.Bool(!d.GuillotineAddAddressToAccessList(a, h.activeUndo()))
	case s.Slot:
		a := h.internAddr(addr)
		k := h.internKey(key)
		_, added := d.GuillotineAddSlotToAccessList(a, k, h.activeUndo())
		num = s.Bool(!added)
	case s.Tload:
		a := h.internAddr(addr)
		k := h.internKey(key)
		out = word256(d.GetTransientState(a, k))
	case s.Tstore:
		a := h.internAddr(addr)
		k := h.internKey(key)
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
		dest = h.internAddr(m.To)
	} else if m.Kind < 3 {
		dest = h.internAddr(m.CodeAddress)
	}
	var err error
	var created accounts.Address
	save := h.frameRefund
	h.frameRefund = 0
	oldHasDelegate := h.hasDelegate
	oldDelegateAddr := h.delegateAddr
	oldTxUndo := h.txUndoActive
	oldHost := e.host
	e.host = h

	// Fallback calls push native IBS snapshots (including CREATE post-Run code
	// deposit failure reverts), so temporarily route mutations inside the
	// fallback subtree to ibs.journal; our jLen watermark keeps exact LIFO order.
	h.txUndoActive = false
	h.hasDelegate = m.Delegated
	if m.Delegated {
		h.delegateAddr = m.CodeAddress
	}
	defer func() {
		e.host = oldHost
		h.frameRefund = save
		h.hasDelegate = oldHasDelegate
		h.delegateAddr = oldDelegateAddr
		h.txUndoActive = oldTxUndo
		h.curAcct = state.GuillotineAccount{}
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
		r.Refund = h.frameRefund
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
	return e.runWithAcct(c, gas, input, readOnly, state.GuillotineAccount{})
}

//go:noinline
func acquireOverflowStateHost(stack *s.HostStack) *stateHost {
	h := stateHostOverflowPool.Get().(*stateHost)
	h.stack = stack
	h.overflow = true

	if h.selfRoot == nil {
		h.selfRoot = h
	}
	if !h.txUndo.IsClean() {
		h.txUndo.Init()
	}
	stack.BindOverflowRootHost(h.selfRoot)
	return h
}

//go:noinline
func (e *EVM) abortRootGuillotine(h *stateHost, db *state.IntraBlockState, jLen int) {
	// Release the handle even if the state backend panics during rollback.
	defer func() {
		e.depth = 0
		e.readOnly = false
		e.host = h
		if h.stack != nil && h.stack.Cancelled && db.GuillotineIsVersioned() {
			h.stack.DeactivateRootHandle()
			h.releaseFramesAndRefs()
		} else {
			e.releaseHost()
		}
	}()
	h.stack.AbortRoot()
	db.GuillotineRevertUndo(&h.txUndo, jLen, 1, 0, 0)
}

//go:noinline
func (h *stateHost) clearRootSlow() {
	if peak := h.directPeak; peak > 0 {
		frames := h.frames[:peak]
		for i := range frames {
			f := &frames[i]
			f.prevCaller = accounts.Address{}
			f.prevAddr = accounts.Address{}
			f.prevAcct = state.GuillotineAccount{}
		}
		h.directPeak = 0
	}
	h.directLen = 0
	if !h.txUndo.IsClean() {
		h.txUndo.Clear()
	}
	h.hasDelegate = false
	h.frameRefund = 0
	if h.valNonZero {
		h.val = uint256.Int{}
		h.valNonZero = false
	}

	if h.overflow {
		h.stack = nil
		h.overflow = false
		stateHostOverflowPool.Put(h)
	}
}

//go:noinline
func acquireRootHostSlow(e *EVM) (*s.HostStack, *stateHost) {
	stack, slot := s.AcquireRootHostStackSlow(uintptr(unsafe.Pointer(e)))
	if slot >= 0 {
		return stack, &stateHostPool[slot].host
	}
	return stack, acquireOverflowStateHost(stack)
}

//go:noinline
func (e *EVM) runRootFallback(stack *s.HostStack, rev int, gasExec uint64, c *Contract, input []byte, hasCodeHash bool, txOut *[]byte) ([]byte, uint64, int64, int, any) {
	var hashes []s.Word
	if len(e.BlobHashes) > 0 {
		hashes = blobHashView(e.BlobHashes)
	}
	return s.ExecuteRootFull(stack, rev, gasExec, input, c.Code, hasCodeHash, hashes, txOut)
}

//go:noinline
func (e *EVM) finishRootGuillotineSlow(h *stateHost, stack *s.HostStack, db *state.IntraBlockState, jLen int, caller accounts.Address, gas mdgas.MdGas, out []byte, leftExec uint64, refund int64, status int, fault any, releaseState uint64) ([]byte, mdgas.MdGas, mdgas.MdGasUsage, error) {
	if fault != nil {
		panic(fault)
	}
	left := gas
	left.Execution = leftExec
	var err error
	if status != 0 {
		err = frameError(status)
		db.GuillotineRevertUndo(&h.txUndo, jLen, 1, 0, 0)
		if err != ErrExecutionReverted {
			left.Execution = 0
		}
	} else if refund != 0 {
		checkState(db.GuillotineApplyRootRefund(refund))
	} else if h.txUndo.HasEntries() {
		db.GuillotineCommitTxUndo(true)
	}
	isSys := caller == systemAddress
	if isSys || !e.frameTrace.TryRecordRootGuillotine() {
		e.frameTrace.RecordRootGuillotineSlow(isSys)
	}
	e.depth = 0
	h.e = nil
	h.caller = accounts.Address{}
	h.addr = accounts.Address{}
	h.curAcct = state.GuillotineAccount{}
	h.txUndoActive = false
	h.addrMarkedNonRev = false
	if h.needsRootCleanup() {
		h.clearRootSlow()
	}
	if releaseState != 0 {
		s.ReleaseRootSlot0(releaseState)
	} else {
		s.ReleaseRootHostStack(stack)
	}
	return out, left, mdgas.MdGasUsage{}, err
}

func (e *EVM) runWithAcct(c Contract, gas mdgas.MdGas, input []byte, readOnly bool, rootAcct state.GuillotineAccount) ([]byte, mdgas.MdGas, mdgas.MdGasUsage, error) {
	depth := e.depth
	e.frameTrace.Dispatch(depth)
	if !s.Replacement {
		out, left, used, err := e.runStock(c, gas, input, readOnly)
		e.frameTrace.RecordFrame(depth, false, isSystemCall(c.Caller()))
		return out, left, used, err
	}
	rules := e.chainRules
	if depth == 0 && !readOnly && !e.readOnly && e.host == nil && rootAcct.Valid() && e.rootOwnsOnlySnapshot &&
		e.config.Tracer == nil && !e.config.RestoreState && c.value.IsZero() &&
		rules.IsCancun && !rules.IsAmsterdam && len(e.config.ExtraEips) == 0 && !e.config.NoRecursion &&
		!dbg.TraceDynamicGas && !dbg.TraceInstructions {
		db := e.intraBlockState
		if db.GuillotineCanUseTxUndo() {
			jLen, revLen := db.GuillotineJournalMark()
			if revLen == 1 {
				if gas.Execution > 1<<63-1 {
					panic("unrepresentable message")
				}
				txOut := e.txOutput
				if txOut != nil {
					e.txOutput = nil
				}
				if e.returnData != nil {
					e.returnData = nil
				}
				e.depth = 1

				stack, releaseState := s.TryAcquireRootSlot0()
				var h *stateHost
				if releaseState != 0 {
					h = &stateHostPool[0].host
				} else {
					stack, h = acquireRootHostSlow(e)
				}
				done := false
				defer func() {
					if !done {
						e.abortRootGuillotine(h, db, jLen)
					}
				}()
				e.host = h
				caller := c.caller
				addr := c.addr
				h.e = e
				h.caller = caller
				h.addr = addr
				h.curAcct = rootAcct
				h.addrMarkedNonRev = true
				h.txUndoActive = true

				rcptPtr := stack.RootRecipientPtr()
				if addr != (accounts.Address{}) {
					raw := unique.Handle[common.Address](addr).Value()
					*rcptPtr = raw
					h.addrRaw = raw
				} else {
					*rcptPtr = s.Address{}
					h.addrRaw = s.Address{}
				}
				if caller != (accounts.Address{}) {
					*stack.RootSenderPtr() = unique.Handle[common.Address](caller).Value()
				} else {
					*stack.RootSenderPtr() = s.Address{}
				}
				hasCodeHash := false
				if len(c.Code) <= 24576 {
					if ch := c.CodeHash; ch != (accounts.CodeHash{}) && ch != emptyCodeHash && ch != zeroCodeHash {
						*stack.RootCodeHashPtr() = unique.Handle[common.Hash](ch).Value()
						hasCodeHash = true
					}
				}
				rev := 12
				if rules.IsOsaka {
					rev = 14
				} else if rules.IsPrague {
					rev = 13
				}

				var (
					out      []byte
					leftExec uint64
					refund   int64
					status   int
					fault    any
				)
				if hasCodeHash && len(e.BlobHashes) == 0 && !stack.NoHashed() {
					out, leftExec, refund, status, fault = s.ExecuteRootFast(stack, rev, gas.Execution, len(c.Code), input, txOut)
					if fault == nil && stack.RootNeedsCode() {
						out, leftExec, refund, status, fault = s.ExecuteRootNeedCode(stack, gas.Execution, input, c.Code, txOut)
					}
				} else {
					out, leftExec, refund, status, fault = e.runRootFallback(stack, rev, gas.Execution, &c, input, hasCodeHash, txOut)
				}
				e.host = nil
				if fault == nil && status == 0 && refund == 0 && !h.needsRootCleanup() && releaseState != 0 &&
					caller != systemAddress && e.frameTrace.TryRecordRootGuillotine() {
					e.depth = 0
					h.e = nil
					h.caller = accounts.Address{}
					h.addr = accounts.Address{}
					h.curAcct = state.GuillotineAccount{}
					h.txUndoActive = false
					h.addrMarkedNonRev = false
					s.ReleaseRootSlot0(releaseState)
					done = true
					gas.Execution = leftExec
					return out, gas, mdgas.MdGasUsage{}, nil
				}
				out, left, used, err := e.finishRootGuillotineSlow(h, stack, db, jLen, caller, gas, out, leftExec, refund, status, fault, releaseState)
				done = true
				return out, left, used, err
			}
		}
	}
	return e.runSlow(&c, gas, input, readOnly, rootAcct)
}

//go:noinline
func (e *EVM) runSlow(c *Contract, gas mdgas.MdGas, input []byte, readOnly bool, rootAcct state.GuillotineAccount) (out []byte, left mdgas.MdGas, used mdgas.MdGasUsage, err error) {
	depth := e.depth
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

	h := e.host
	if depth == 0 && h != nil && h.e == nil {
		e.releaseHost()
		h = nil
	}
	ownHost := false
	if h == nil {
		stack := s.AcquireHostStackFor(uintptr(unsafe.Pointer(e)))
		if slot := stack.PoolSlot(); slot >= 0 {
			h = &stateHostPool[slot].host
		} else {
			h = stateHostOverflowPool.Get().(*stateHost)
			h.stack = stack
			h.overflow = true
		}
		e.host = h
		ownHost = true
	}

	var (
		prevCaller           accounts.Address
		prevAddr             accounts.Address
		prevAddrRaw          s.Address
		prevAcct             state.GuillotineAccount
		prevVal              uint256.Int
		prevAddrMarkedNonRev bool
		prevValNonZero       bool
	)
	if !ownHost {
		prevCaller = h.caller
		prevAddr = h.addr
		prevAddrRaw = h.addrRaw
		prevAcct = h.curAcct
		prevVal = h.val
		prevAddrMarkedNonRev = h.addrMarkedNonRev
		prevValNonZero = h.valNonZero
	}
	toRaw := c.Address().Value()
	h.e = e
	h.caller = c.Caller()
	h.addr = c.Address()
	h.addrRaw = toRaw
	h.curAcct = rootAcct
	h.val = c.Value()
	h.valNonZero = !h.val.IsZero()
	h.addrMarkedNonRev = rootAcct.Valid()
	txUndoOwned := false
	if ownHost {
		h.directLen = 0
		h.directPeak = 0
		h.hasDelegate = false
		h.frameRefund = 0
		if depth == 0 && e.rootOwnsOnlySnapshot && tr == nil && !e.config.RestoreState && db.GuillotineCanUseTxUndo() {
			if !h.txUndo.IsClean() {
				h.txUndo.Init()
			}
			h.txUndoActive = true
			txUndoOwned = true
		} else {
			h.txUndoActive = false
		}
	}
	done := false
	defer func() {
		var x any
		if !done {
			x = recover()
			if x != nil {
				if txUndoOwned {
					db.GuillotineRevertUndo(&h.txUndo, jLen, revLen, 0, 0)
				} else {
					db.GuillotineRevertMark(jLen, revLen)
				}
			}
		}
		if ownHost {
			if h.stack != nil && h.stack.Cancelled && db.GuillotineIsVersioned() {
				h.releaseFramesAndRefs()
			} else {
				e.releaseHost()
			}
		} else {
			h.caller = prevCaller
			h.addr = prevAddr
			h.addrRaw = prevAddrRaw
			h.curAcct = prevAcct
			h.val = prevVal
			h.valNonZero = prevValNonZero
			h.addrMarkedNonRev = prevAddrMarkedNonRev
		}
		e.depth--
		e.readOnly = prev
		if x != nil {
			panic(x)
		}
	}()
	var hashes []s.Word
	if depth == 0 && len(e.BlobHashes) > 0 {
		hashes = blobHashView(e.BlobHashes)
	}
	var valWord s.Word
	if !h.val.IsZero() {
		valWord = h.val.Bytes32()
	}
	codeAddr := toRaw
	if h.hasDelegate {
		codeAddr = h.delegateAddr
	}
	rev := 12
	if e.chainRules.IsOsaka {
		rev = 14
	} else if e.chainRules.IsPrague {
		rev = 13
	}
	var codeHashWord s.Word
	hasCodeHash := len(c.Code) > 0 && len(c.Code) <= 24576 && !c.CodeHash.IsEmpty()
	if hasCodeHash {
		codeHashWord = c.CodeHash.Value()
	}
	m := s.Message{
		Stack:        h.stack,
		Revision:     rev,
		From:         c.Caller().Value(),
		To:           toRaw,
		CodeAddress:  codeAddr,
		Value:        valWord,
		CodeHash:     codeHashWord,
		HasCodeHash:  hasCodeHash,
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
	r := s.ExecuteLazy(h, hashes, depth > 0, &m, c.Code)
	left = gas
	left.Execution = r.Left
	out = r.Output
	err = frameError(r.Status)
	h.frameRefund = r.Refund
	if txUndoOwned {
		if r.Status != 0 {
			// Root call failed/reverted: unwind call-scoped undo + journal back to
			// Run entry before EVM.Call's handleFrameRevert rolls back pre-Run entries.
			db.GuillotineRevertUndo(&h.txUndo, jLen, revLen, 0, 0)
			h.txUndoActive = false
			txUndoOwned = false
		} else {
			hadUndo := h.txUndo.HasEntries()
			if r.Refund != 0 {
				checkState(db.GuillotineApplyRootRefund(r.Refund))
			} else if hadUndo {
				db.GuillotineCommitTxUndo(true)
			}
			h.txUndoActive = false
			txUndoOwned = false
		}
	} else if depth == 0 && r.Status == 0 && r.Refund != 0 {
		if r.Refund < 0 {
			checkState(db.SubRefund(uint64(-r.Refund)))
		} else {
			db.AddRefund(uint64(r.Refund))
		}
	}
	e.frameTrace.RecordFrame(depth, false, isSystemCall(c.Caller()))
	done = true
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

//go:noinline
func (h *stateHost) publishFastCallSlow(wbAddr *s.Address, wbData *s.Change, wbCount int32) bool {
	records := unsafe.Slice(wbData, int(wbCount))
	return h.PublishPtr(wbAddr, records)
}

func (h *stateHost) PublishAndReadSlotPtr(wbAddr *s.Address, wbRecords []s.Change, addr *s.Address, key *s.Word, origOut, curOut *s.Word) int32 {
	if len(wbRecords) > 0 && !h.PublishPtr(wbAddr, wbRecords) {
		return -1
	}
	return h.ReadSlotPtr(addr, key, origOut, curOut)
}

//go:noinline
func fillFastCallOutFromDirectPrep(out *s.FastCallCOut, dp *s.DirectCallPrep, effCodeAddr s.Address, delegated bool) []byte {
	if dp.Mode == 1 {
		n := len(dp.Code)
		var dflags uint8
		if dp.Static {
			dflags |= s.DirectFlagStatic
		}
		if dp.HasCodeHash {
			out.DirectCodeHash = dp.CodeHash
			out.DirectFetchAddr = dp.FetchCodeAddr
			dflags |= s.DirectFlagHasHash
		}
		out.DirectCodeLen = uintptr(n)
		out.DirectSender = dp.Sender
		out.DirectRecipient = dp.Recipient
		out.DirectCodeAddr = dp.CodeAddress
		if isZeroWordPtr(&dp.Value) {
			dflags |= s.DirectFlagValZero
		} else {
			out.DirectValue = dp.Value
		}
		if n > 256 && out.HasHashedExec != 0 && dp.HasCodeHash && dp.AllowOmitCode {
			out.DirectFlags = dflags | s.DirectFlagOmitCode
			out.DirectReady = 1
			return nil
		}
		out.DirectFlags = dflags
		out.DirectReady = 1
		return dp.Code
	}
	if dp.Mode == 2 {
		out.FcFlags |= s.FcFlagEmptyOK
		return nil
	}
	out.DirectCodeAddr = effCodeAddr
	if delegated {
		out.FcFlags |= s.FcFlagDelegated
	}
	return nil
}

//go:noinline
func (h *stateHost) prepareFastCallFallbackDirect(req *s.FastCallCReq, out *s.FastCallCOut, fwd uint64) []byte {
	var dp s.DirectCallPrep
	if out.TryDirect != 0 {
		dp = h.PrepareDirectCall(s.DirectCallReq{
			To:          req.Recipient,
			CodeAddress: req.CodeAddress,
			Value:       req.Value,
			Gas:         fwd,
			Kind:        int(req.Kind),
			Static:      req.Flags&1 != 0,
		})
	}
	return fillFastCallOutFromDirectPrep(out, &dp, req.CodeAddress, false)
}

//go:noinline
func (h *stateHost) prepareFastCallNotFastOK(e *EVM, db *state.IntraBlockState, undo *state.GuillotineTxUndo, dest accounts.Address, extraGas uint64, codeSize int, code23 [23]byte, hintState uint8, req *s.FastCallCReq, out *s.FastCallCOut) []byte {
	effCodeAddr := req.CodeAddress
	delegated := false
	hasDelegate := false
	var delegateAddr s.Address
	if req.PragueDelegation != 0 {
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
			delKey := h.internAddrPtr(&delegateAddr)
			delWarm := !db.GuillotineAddAddressToAccessList(delKey, undo)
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
	req.ExtraGas = extraGas
	if extraGas > req.AvailableGas {
		req.OOG = 1
		return nil
	}
	rem := req.AvailableGas - extraGas
	maxFwd := rem - rem/64
	fwd := req.RequestedGas
	if fwd > maxFwd {
		fwd = maxFwd
	}
	req.ForwardedGas = fwd
	req.OOG = 0
	if hintState != 0 {
		out.HintLen = uintptr(codeSize)
		out.HintState = hintState
		if hintState == 2 {
			out.HintCode23 = code23
		}
	}
	if hasDelegate {
		out.FcFlags |= s.FcFlagHasDelegate
		out.FcDelegateAddr = delegateAddr
	}
	var dp s.DirectCallPrep
	if out.TryDirect != 0 {
		dp = h.PrepareDirectCall(s.DirectCallReq{
			To:          req.Recipient,
			CodeAddress: effCodeAddr,
			Value:       req.Value,
			Gas:         fwd,
			Kind:        int(req.Kind),
			Static:      req.Flags&1 != 0,
			Delegated:   delegated,
		})
	}
	return fillFastCallOutFromDirectPrep(out, &dp, effCodeAddr, delegated)
}

func (h *stateHost) PublishAndPrepareFastCallDirect(wbAddr *s.Address, wbData *s.Change, wbCount int32, req *s.FastCallCReq, out *s.FastCallCOut) ([]byte, bool) {
	e := h.e
	db := e.intraBlockState
	undo := h.activeUndo()
	if wbCount != 0 {
		h.stack.SetWBPhase(true)
		var ok bool
		if wbCount == 1 && !e.readOnly && addrEqPtr(wbAddr, &h.addrRaw) {
			if unsafe.Sizeof(state.GuillotineChange{}) != unsafe.Sizeof(s.Change{}) {
				panic("writeback change layout mismatch")
			}
			var key1 [1]accounts.StorageKey
			kp := (*[4]uint64)(unsafe.Pointer(&wbData.Key))
			if (kp[0] | kp[1] | kp[2] | kp[3]) == 0 {
				key1[0] = accounts.ZeroKey
			} else {
				kidx := (uint(wbData.Key[31]) ^ uint(wbData.Key[0]) ^ (uint(wbData.Key[30]) << 1)) & keyCacheMask
				ke := &h.keyCache[kidx]
				kq := (*[4]uint64)(unsafe.Pointer(&ke.raw))
				if ke.key != accounts.NilKey && (kp[0]^kq[0])|(kp[1]^kq[1])|(kp[2]^kq[2])|(kp[3]^kq[3]) == 0 {
					key1[0] = ke.key
				} else {
					key1[0] = h.internKeySlow(&wbData.Key, kidx)
				}
			}
			batch := unsafe.Slice((*state.GuillotineChange)(unsafe.Pointer(wbData)), 1)
			ok = db.GuillotinePublishAcct(h.addr, batch, key1[:], h.curAcct, h.addrMarkedNonRev, undo)
		} else {
			ok = h.publishFastCallSlow(wbAddr, wbData, wbCount)
		}
		h.stack.SetWBPhase(false)
		if !ok {
			return nil, false
		}
	}

	var dest accounts.Address
	codeAddrPtr := &req.CodeAddress
	if addrEqPtr(codeAddrPtr, &h.addrRaw) {
		dest = h.addr
	} else {
		aidx := (uint(codeAddrPtr[19]) ^ (uint(codeAddrPtr[18]) << 2)) & addrCacheMask
		ae := &h.addrCache[aidx]
		if ae.addr != accounts.NilAddress && addrEqPtr(&ae.raw, codeAddrPtr) {
			dest = ae.addr
		} else {
			dest = h.internAddrSlow(codeAddrPtr, aidx)
		}
	}
	var (
		fastCode   accounts.Code
		destAcct   state.GuillotineAccount
		codeSize   int
		fwd        uint64
		needMarkNR bool
	)
	if out.FcKnownWarm != 0 {
		rem := req.AvailableGas
		maxFwd := rem - rem/64
		fwd = req.RequestedGas
		if fwd > maxFwd {
			fwd = maxFwd
		}
		req.ExtraGas = 0
		req.ForwardedGas = fwd
		req.OOG = 0
		kind := req.Kind
		if !(out.TryDirect != 0 && e.config.Tracer == nil && !e.config.RestoreState && !e.config.NoRecursion && !dbg.TraceTransactionIO && !e.abort.Load() &&
			uint32(kind) <= 2 && h.directLen < 64 && e.depth <= int(params.CallCreateDepth) &&
			(kind == 1 || isZeroWordPtr(&req.Value))) {
			return h.prepareFastCallFallbackDirect(req, out, fwd), true
		}
		if e.customPrecompiles || !stdPrecompilePrefixOK || isLowPrecompilePtr(codeAddrPtr) {
			if _, isPre := e.precompiles[dest]; isPre {
				return h.prepareFastCallFallbackDirect(req, out, fwd), true
			}
		}
		if kind == 0 && req.Flags&1 == 0 && isSystemCall(h.addr) {
			return h.prepareFastCallFallbackDirect(req, out, fwd), true
		}
		var fastOK bool
		fastCode, destAcct, fastOK = db.GuillotineDirectCallCode(dest)
		if !fastOK {
			return h.prepareFastCallFallbackDirect(req, out, fwd), true
		}
		codeSize = len(fastCode.Bytes)
	} else {
		warm, fc, da, fastOK, csz, code23, hintState := db.GuillotineWarmAndDirectCall(dest, undo)
		var extraGas uint64
		if !warm {
			extraGas = req.ColdSurcharge
		}
		if !fastOK {
			return h.prepareFastCallNotFastOK(e, db, undo, dest, extraGas, csz, code23, hintState, req, out), true
		}
		req.ExtraGas = extraGas
		if extraGas > req.AvailableGas {
			req.OOG = 1
			return nil, true
		}
		rem := req.AvailableGas - extraGas
		maxFwd := rem - rem/64
		fwd = req.RequestedGas
		if fwd > maxFwd {
			fwd = maxFwd
		}
		req.ForwardedGas = fwd
		req.OOG = 0
		out.HintLen = uintptr(csz)
		out.HintState = 1
		kind := req.Kind
		if !(out.TryDirect != 0 && e.config.Tracer == nil && !e.config.RestoreState && !e.config.NoRecursion && !dbg.TraceTransactionIO && !e.abort.Load() &&
			uint32(kind) <= 2 && h.directLen < 64 && e.depth <= int(params.CallCreateDepth) &&
			(kind == 1 || isZeroWordPtr(&req.Value))) {
			return h.prepareFastCallFallbackDirect(req, out, fwd), true
		}
		if e.customPrecompiles || !stdPrecompilePrefixOK || isLowPrecompilePtr(codeAddrPtr) {
			if _, isPre := e.precompiles[dest]; isPre {
				return h.prepareFastCallFallbackDirect(req, out, fwd), true
			}
		}
		if kind == 0 && req.Flags&1 == 0 && isSystemCall(h.addr) {
			return h.prepareFastCallFallbackDirect(req, out, fwd), true
		}
		fastCode = fc
		destAcct = da
		codeSize = csz
		needMarkNR = true
	}

	if needMarkNR {
		db.GuillotineMarkNonRevAccess(dest)
	}
	jLen, revLen := db.GuillotineJournalMark()
	var uAcc, uState int
	if undo != nil {
		uAcc, uState = undo.Marks()
	}
	caller := h.addr
	callerRaw := h.addrRaw
	frameDepth := e.depth
	e.frameTrace.Dispatch(frameDepth)
	n := h.directLen
	f := &h.frames[n]
	f.prevCaller = h.caller
	f.prevAddr = caller
	f.prevAddrRaw = callerRaw
	f.prevAcct = h.curAcct
	f.prevValNonZero = h.valNonZero
	if h.valNonZero {
		f.prevVal = h.val
	}
	f.jLen = jLen
	f.revLen = revLen
	f.uAcc = uAcc
	f.uState = uState
	f.codeLen = codeSize
	f.gas = fwd
	f.depth = frameDepth
	f.prevReadOnly = e.readOnly
	f.prevAddrMarkedNonRev = h.addrMarkedNonRev
	h.directLen = n + 1
	if n+1 > h.directPeak {
		h.directPeak = n + 1
	}
	e.depth = frameDepth + 1

	var dflags uint8
	childStatic := e.readOnly
	kind := req.Kind
	if kind == 0 {
		if req.Flags&1 != 0 {
			childStatic = true
		}
		e.readOnly = childStatic
		h.caller = caller
		h.addr = dest
		h.addrRaw = *codeAddrPtr
		h.curAcct = destAcct
		if h.valNonZero {
			h.val = uint256.Int{}
			h.valNonZero = false
		}
		h.addrMarkedNonRev = true
		out.DirectSender = callerRaw
		dflags = s.DirectFlagCallZero
	} else if kind == 1 {
		out.DirectSender = h.caller.Value()
		out.DirectRecipient = callerRaw
		out.DirectCodeAddr = callerRaw
		out.DirectFetchAddr = *codeAddrPtr
		if h.valNonZero {
			out.DirectValue = h.val.Bytes32()
		} else {
			dflags = s.DirectFlagValZero
		}
	} else {
		h.caller = caller
		if h.valNonZero {
			h.val = uint256.Int{}
			h.valNonZero = false
		}
		out.DirectSender = callerRaw
		out.DirectRecipient = callerRaw
		out.DirectCodeAddr = callerRaw
		out.DirectFetchAddr = *codeAddrPtr
		dflags = s.DirectFlagValZero
	}
	if childStatic {
		dflags |= s.DirectFlagStatic
	}
	out.DirectCodeLen = uintptr(codeSize)
	if codeSize <= 24576 {
		if ch := fastCode.Hash; ch != (accounts.CodeHash{}) && ch != emptyCodeHash && ch != zeroCodeHash {
			out.DirectCodeHash = unique.Handle[common.Hash](ch).Value()
			dflags |= s.DirectFlagHasHash
			if codeSize > 256 && out.HasHashedExec != 0 {
				out.DirectFlags = dflags | s.DirectFlagOmitCode
				out.DirectReady = 1
				return nil, true
			}
		}
	}
	out.DirectFlags = dflags
	out.DirectReady = 1
	return fastCode.Bytes, true
}

func (h *stateHost) PublishAndPrepareFastCall(wbAddr s.Address, wbRecords []s.Change, req *s.FastCallReq, prep *s.FastCallPrep) ([]byte, bool) {
	if len(wbRecords) > 0 {
		h.stack.SetWBPhase(true)
		ok := h.PublishPtr(&wbAddr, wbRecords)
		h.stack.SetWBPhase(false)
		if !ok {
			return nil, false
		}
	}
	return h.PrepareFastCall(req, prep), true
}

func (h *stateHost) PublishAndReadSlot(wbAddr s.Address, wbRecords []s.Change, addr s.Address, key s.Word) (orig, cur s.Word, warm, ok bool) {
	if len(wbRecords) > 0 && !h.PublishPtr(&wbAddr, wbRecords) {
		return orig, cur, false, false
	}
	return h.ReadSlot(addr, key)
}

func (h *stateHost) PrepareFastCall(req *s.FastCallReq, prep *s.FastCallPrep) []byte {
	e := h.e
	db := e.IntraBlockState()
	undo := h.activeUndo()
	dest := h.internAddr(req.CodeAddress)
	warm, fastCode, destAcct, fastOK, codeSize, code23, hintState := db.GuillotineWarmAndDirectCall(dest, undo)
	var extraGas uint64
	if !warm {
		extraGas = req.ColdSurcharge
	}
	if fastOK {
		if extraGas > req.AvailableGas {
			*prep = s.FastCallPrep{OOG: true, ExtraGas: extraGas}
			return nil
		}
		rem := req.AvailableGas - extraGas
		maxFwd := rem - rem/64
		fwd := req.RequestedGas
		if fwd > maxFwd {
			fwd = maxFwd
		}
		if req.TryDirect && e.config.Tracer == nil && !e.config.RestoreState && !e.config.NoRecursion && !dbg.TraceTransactionIO && !e.abort.Load() &&
			req.Kind <= 2 && h.directLen < 64 && e.depth <= int(params.CallCreateDepth) &&
			(req.Value == (s.Word{}) || req.Kind == 1) {
			isPre := false
			if e.customPrecompiles || !stdPrecompilePrefixOK || isLowPrecompileRaw(req.CodeAddress) {
				_, isPre = e.precompiles[dest]
			}
			if !isPre && !(req.Kind == 0 && !req.Static && isSystemCall(h.addr)) {
				db.GuillotineMarkNonRevAccess(dest)
				jLen, revLen := db.GuillotineJournalMark()
				var uAcc, uState int
				if undo != nil {
					uAcc, uState = undo.Marks()
				}
				caller := h.addr
				callerRaw := h.addrRaw
				var (
					childCaller           accounts.Address
					childCallerRaw        s.Address
					childAddr             accounts.Address
					childRaw              s.Address
					childAcct             state.GuillotineAccount
					childVal              uint256.Int
					childStatic           = e.readOnly
					childAddrMarkedNonRev bool
				)
				switch req.Kind {
				case 0:
					childCaller = caller
					childCallerRaw = callerRaw
					childAddr = dest
					childRaw = req.CodeAddress
					childAcct = destAcct
					childAddrMarkedNonRev = true
					if req.Static {
						childStatic = true
					}
				case 1:
					childCaller = h.caller
					childCallerRaw = h.caller.Value()
					childAddr = caller
					childRaw = callerRaw
					childAcct = h.curAcct
					childVal = h.val
					childAddrMarkedNonRev = h.addrMarkedNonRev
				case 2:
					childCaller = caller
					childCallerRaw = callerRaw
					childAddr = caller
					childRaw = callerRaw
					childAcct = h.curAcct
					childAddrMarkedNonRev = h.addrMarkedNonRev
				}
				frameDepth := e.depth
				e.frameTrace.Dispatch(frameDepth)
				n := h.directLen
				f := &h.frames[n]
				f.prevCaller = h.caller
				f.prevAddr = h.addr
				f.prevAddrRaw = callerRaw
				f.prevAcct = h.curAcct
				f.prevValNonZero = h.valNonZero
				if h.valNonZero {
					f.prevVal = h.val
				}
				f.jLen = jLen
				f.revLen = revLen
				f.uAcc = uAcc
				f.uState = uState
				f.codeLen = codeSize
				f.gas = fwd
				f.depth = frameDepth
				f.prevReadOnly = e.readOnly
				f.prevAddrMarkedNonRev = h.addrMarkedNonRev
				h.directLen = n + 1

				if n+1 > h.directPeak {
					h.directPeak = n + 1
				}
				e.depth++
				e.readOnly = childStatic
				h.caller = childCaller
				h.addr = childAddr
				h.addrRaw = childRaw
				h.curAcct = childAcct
				if !childVal.IsZero() {
					h.val = childVal
					h.valNonZero = true
				} else if h.valNonZero {
					h.val = uint256.Int{}
					h.valNonZero = false
				}
				h.addrMarkedNonRev = childAddrMarkedNonRev
				prep.OOG = false
				prep.HasDelegate = false
				prep.Mode = 1
				prep.Static = childStatic
				prep.Sender = childCallerRaw
				prep.Recipient = childRaw
				prep.CodeAddress = childRaw
				if childVal.IsZero() {
					prep.Value = s.Word{}
				} else {
					prep.Value = childVal.Bytes32()
				}
				prep.ExtraGas = extraGas
				prep.ForwardedGas = fwd
				prep.HintLen = codeSize
				prep.HintState = 1
				prep.FetchCodeAddr = req.CodeAddress
				if codeSize <= 24576 && !fastCode.Hash.IsEmpty() {
					prep.CodeHash = fastCode.Hash.Value()
					prep.HasCodeHash = true
					prep.AllowOmitCode = true
				} else {
					prep.HasCodeHash = false
					prep.AllowOmitCode = false
				}
				return fastCode.Bytes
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
			Mode:          dp.Mode,
			Static:        dp.Static,
			Sender:        dp.Sender,
			Recipient:     dp.Recipient,
			CodeAddress:   dp.CodeAddress,
			FetchCodeAddr: dp.FetchCodeAddr,
			CodeHash:      dp.CodeHash,
			HasCodeHash:   dp.HasCodeHash,
			AllowOmitCode: dp.AllowOmitCode,
			Value:         dp.Value,
			ExtraGas:      extraGas,
			ForwardedGas:  fwd,
			EffCodeAddr:   req.CodeAddress,
			HintLen:       codeSize,
			HintState:     1,
		}
		return dp.Code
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
			delKey := h.internAddr(delegateAddr)
			delWarm := !db.GuillotineAddAddressToAccessList(delKey, undo)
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
		return nil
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
		Mode:          dp.Mode,
		Static:        dp.Static,
		Sender:        dp.Sender,
		Recipient:     dp.Recipient,
		CodeAddress:   dp.CodeAddress,
		FetchCodeAddr: dp.FetchCodeAddr,
		CodeHash:      dp.CodeHash,
		HasCodeHash:   dp.HasCodeHash,
		AllowOmitCode: dp.AllowOmitCode,
		Value:         dp.Value,
		ExtraGas:      extraGas,
		ForwardedGas:  fwd,
		Delegated:     delegated,
		EffCodeAddr:   effCodeAddr,
		HasDelegate:   hasDelegate,
		DelegateAddr:  delegateAddr,
		HintLen:       codeSize,
		HintCode23:    code23,
		HintState:     hintState,
	}
	return dp.Code
}

func (h *stateHost) AllowsBorrowedInput() bool {
	return h.e.config.Tracer == nil
}

func (h *stateHost) AllowsDirectCall() bool {
	e := h.e
	return e.config.Tracer == nil && !e.config.RestoreState && !e.config.NoRecursion && !dbg.TraceTransactionIO
}

func (h *stateHost) DirectDepth() int {
	return int(h.directLen)
}

func (h *stateHost) PrepareDirectCall(req s.DirectCallReq) s.DirectCallPrep {
	e := h.e
	if e.config.Tracer != nil || e.config.RestoreState || e.config.NoRecursion || dbg.TraceTransactionIO || e.abort.Load() ||
		req.Kind > 2 || h.directLen >= 64 || e.depth > int(params.CallCreateDepth) {
		return s.DirectCallPrep{}
	}
	targetRaw := req.To
	if req.Kind != 0 {
		targetRaw = req.CodeAddress
	}
	dest := h.internAddr(targetRaw)
	if !req.Delegated {
		if e.customPrecompiles || !stdPrecompilePrefixOK || isLowPrecompileRaw(targetRaw) {
			if _, isPre := e.precompiles[dest]; isPre {
				return s.DirectCallPrep{}
			}
		}
	}
	db := e.IntraBlockState()
	undo := h.activeUndo()
	caller := h.addr
	callerRaw := h.addrRaw
	var (
		val                   uint256.Int
		childCaller           accounts.Address
		childAddr             accounts.Address
		childRaw              s.Address
		childAcct             state.GuillotineAccount
		childVal              uint256.Int
		childStatic           = e.readOnly
		childAddrMarkedNonRev bool
		allowOmitCode         bool
		code                  accounts.Code
		err                   error
		jLen                  int
		revLen                int
		uAcc                  int
		uState                int
	)
	if !req.Delegated && req.Value == (s.Word{}) && (req.Kind == 0 || req.Kind == 1 || req.Kind == 2) {
		if fastCode, fastAcct, ok := db.GuillotineDirectCallCode(dest); ok {
			if req.Kind == 0 && !req.Static && isSystemCall(caller) && e.chainRules.IsAura {
				// System calls on AuRa must touch caller; use general path below.
			} else {
				code = fastCode
				allowOmitCode = true
				jLen, revLen = db.GuillotineJournalMark()
				if undo != nil {
					uAcc, uState = undo.Marks()
				}
				switch req.Kind {
				case 0:
					childCaller = caller
					childAddr = dest
					childRaw = targetRaw
					childAcct = fastAcct
					childAddrMarkedNonRev = true
					if req.Static {
						childStatic = true
					}
				case 1:
					childCaller = h.caller
					childAddr = caller
					childRaw = callerRaw
					childAcct = h.curAcct
					childVal = h.val
					childAddrMarkedNonRev = h.addrMarkedNonRev
				case 2:
					childCaller = caller
					childAddr = caller
					childRaw = callerRaw
					childAcct = h.curAcct
					childAddrMarkedNonRev = h.addrMarkedNonRev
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
			codeKey = h.internAddr(req.CodeAddress)
		}
		code, err = db.EvmcRawCode(codeKey)
		allowOmitCode = !db.GuillotineIsVersioned()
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
	if undo != nil {
		uAcc, uState = undo.Marks()
	}
	switch req.Kind {
	case 0:
		if req.Static {
			if err := db.TouchAccount(dest); err != nil {
				if undo != nil {
					db.GuillotineRevertUndo(undo, jLen, revLen, uAcc, uState)
				} else {
					db.GuillotineRevertMark(jLen, revLen)
				}
				panic(fmt.Errorf("%w: %w", ErrIntraBlockStateFailed, err))
			}
			childCaller = caller
			childAddr = dest
			childRaw = targetRaw
			childStatic = true
			childAddrMarkedNonRev = true
		} else {
			exist := !req.Delegated && !db.GuillotineIsVersioned()
			if !exist {
				exist, err = db.Exist(dest)
				if err != nil {
					if undo != nil {
						db.GuillotineRevertUndo(undo, jLen, revLen, uAcc, uState)
					} else {
						db.GuillotineRevertMark(jLen, revLen)
					}
					panic(fmt.Errorf("%w: %w", ErrIntraBlockStateFailed, err))
				}
			}
			if !exist {
				if e.chainRules.IsEIP161Enabled() && val.IsZero() {
					return s.DirectCallPrep{Mode: 2}
				}
				if err := db.CreateAccount(dest, false); err != nil {
					if undo != nil {
						db.GuillotineRevertUndo(undo, jLen, revLen, uAcc, uState)
					} else {
						db.GuillotineRevertMark(jLen, revLen)
					}
					panic(fmt.Errorf("%w: %w", ErrIntraBlockStateFailed, err))
				}
			}
			syscall := isSystemCall(caller)
			if syscall && val.IsZero() {
				if e.chainRules.IsAura {
					if err := db.TouchAccount(caller); err != nil {
						if undo != nil {
							db.GuillotineRevertUndo(undo, jLen, revLen, uAcc, uState)
						} else {
							db.GuillotineRevertMark(jLen, revLen)
						}
						panic(fmt.Errorf("%w: %w", ErrIntraBlockStateFailed, err))
					}
				}
			} else {
				if err := e.Context.Transfer(db, caller, dest, val, false, e.chainRules); err != nil {
					if undo != nil {
						db.GuillotineRevertUndo(undo, jLen, revLen, uAcc, uState)
					} else {
						db.GuillotineRevertMark(jLen, revLen)
					}
					panic(fmt.Errorf("%w: %w", ErrIntraBlockStateFailed, err))
				}
			}
			childCaller = caller
			childAddr = dest
			childRaw = targetRaw
			childVal = val
			childAddrMarkedNonRev = true
		}
	case 1:
		childCaller = h.caller
		childAddr = caller
		childRaw = callerRaw
		childAcct = h.curAcct
		childVal = h.val
		childAddrMarkedNonRev = h.addrMarkedNonRev
	case 2:
		childCaller = caller
		childAddr = caller
		childRaw = callerRaw
		childAcct = h.curAcct
		childVal = val
		childAddrMarkedNonRev = h.addrMarkedNonRev
	default:
		return s.DirectCallPrep{}
	}
prepared:
	frameDepth := e.depth
	e.frameTrace.Dispatch(frameDepth)
	n := h.directLen
	f := &h.frames[n]
	f.prevCaller = h.caller
	f.prevAddr = h.addr
	f.prevAddrRaw = callerRaw
	f.prevAcct = h.curAcct
	f.prevValNonZero = h.valNonZero
	if h.valNonZero {
		f.prevVal = h.val
	}
	f.jLen = jLen
	f.revLen = revLen
	f.uAcc = uAcc
	f.uState = uState
	f.codeLen = code.Len()
	f.gas = req.Gas
	f.depth = frameDepth
	f.prevReadOnly = e.readOnly
	f.prevAddrMarkedNonRev = h.addrMarkedNonRev
	h.directLen = n + 1

	if n+1 > h.directPeak {
		h.directPeak = n + 1
	}
	e.depth++
	e.readOnly = childStatic
	h.caller = childCaller
	h.addr = childAddr
	h.addrRaw = childRaw
	h.curAcct = childAcct
	if !childVal.IsZero() {
		h.val = childVal
		h.valNonZero = true
	} else if h.valNonZero {
		h.val = uint256.Int{}
		h.valNonZero = false
	}
	h.addrMarkedNonRev = childAddrMarkedNonRev
	codeAddr := childRaw
	if req.Delegated {
		codeAddr = req.CodeAddress
	}
	var valOut s.Word
	if !childVal.IsZero() {
		valOut = childVal.Bytes32()
	}
	fetchAddr := targetRaw
	if req.Delegated {
		fetchAddr = req.CodeAddress
	}
	var hashVal s.Word
	hasHash := code.Len() <= 24576 && !code.Hash.IsEmpty()
	if hasHash {
		hashVal = code.Hash.Value()
	}
	return s.DirectCallPrep{
		Mode:          1,
		Static:        childStatic,
		Sender:        childCaller.Value(),
		Recipient:     childRaw,
		CodeAddress:   codeAddr,
		FetchCodeAddr: fetchAddr,
		CodeHash:      hashVal,
		HasCodeHash:   hasHash,
		AllowOmitCode: allowOmitCode,
		Value:         valOut,
		Code:          code.Bytes,
	}
}

func (h *stateHost) PrepareDirectCreate(req s.DirectCreateReq) s.DirectCreatePrep {
	e := h.e
	if e.config.Tracer != nil || e.config.RestoreState || e.config.NoRecursion || dbg.TraceTransactionIO || e.abort.Load() ||
		e.readOnly || e.chainRules.IsAmsterdam || !e.chainRules.IsCancun || !e.chainRules.IsLondon || !e.chainRules.IsHomestead || !e.chainRules.IsBerlin || !e.chainRules.IsEIP161Enabled() ||
		h.directLen >= 64 || e.depth > int(params.CallCreateDepth) || len(req.InitCode) == 0 {
		return s.DirectCreatePrep{}
	}
	db := e.IntraBlockState()
	undo := h.activeUndo()
	caller := h.addr
	callerRaw := h.addrRaw
	var val uint256.Int
	if req.Value != (s.Word{}) {
		val.SetBytes32(req.Value[:])
	}
	var (
		nonce        uint64
		contractRaw  s.Address
		contractAddr accounts.Address
		newAcct      state.GuillotineAccount
		jLen, revLen int
		uAcc, uState int
	)
	if n, resolvedCaller, balOK, fast := db.GuillotineDirectCreateCaller(caller, h.curAcct, val); fast {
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
			contractRaw = types.CreateAddress2(callerRaw, req.Salt, h.internCodeHash(crypto.Keccak256Hash(req.InitCode)))
		} else {
			contractRaw = types.CreateAddress(callerRaw, nonce)
		}
		contractAddr = accounts.InternAddress(contractRaw)
		var status uint8
		var needTransfer bool
		var err error
		jLen, revLen, uAcc, uState, status, needTransfer, newAcct, err = db.GuillotineDirectCreateSetup(caller, resolvedCaller, h.addrMarkedNonRev, nonce, contractAddr, val, isSystemCall(caller), undo)
		if err != nil {
			panic(fmt.Errorf("%w: %w", ErrIntraBlockStateFailed, err))
		}
		if status == 4 {
			return s.DirectCreatePrep{Mode: 4}
		}
		if needTransfer {
			if err := e.Context.Transfer(db, caller, contractAddr, val, false, e.chainRules); err != nil {
				if undo != nil {
					db.GuillotineRevertUndo(undo, jLen, revLen, uAcc, uState)
				} else {
					db.GuillotineRevertMark(jLen, revLen)
				}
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
			contractRaw = types.CreateAddress2(callerRaw, req.Salt, h.internCodeHash(crypto.Keccak256Hash(req.InitCode)))
		} else {
			contractRaw = types.CreateAddress(callerRaw, nonce)
		}
		contractAddr = accounts.InternAddress(contractRaw)
		if err := db.SetNonce(caller, nonce+1, tracing.NonceChangeContractCreator); err != nil {
			panic(fmt.Errorf("%w: %w", ErrIntraBlockStateFailed, err))
		}
		db.GuillotineAddAddressToAccessList(contractAddr, undo)
		db.MarkAddressAccess(contractAddr, false)
		collision, err := e.hasCreateCollision(contractAddr)
		if err != nil {
			panic(fmt.Errorf("%w: %w", ErrIntraBlockStateFailed, err))
		}
		if collision {
			return s.DirectCreatePrep{Mode: 4}
		}
		jLen, revLen = db.GuillotineJournalMark()
		if undo != nil {
			uAcc, uState = undo.Marks()
		}
		if err := db.CreateAccount(contractAddr, true); err != nil {
			if undo != nil {
				db.GuillotineRevertUndo(undo, jLen, revLen, uAcc, uState)
			} else {
				db.GuillotineRevertMark(jLen, revLen)
			}
			panic(fmt.Errorf("%w: %w", ErrIntraBlockStateFailed, err))
		}
		if err := db.SetNonce(contractAddr, 1, tracing.NonceChangeNewContract); err != nil {
			if undo != nil {
				db.GuillotineRevertUndo(undo, jLen, revLen, uAcc, uState)
			} else {
				db.GuillotineRevertMark(jLen, revLen)
			}
			panic(fmt.Errorf("%w: %w", ErrIntraBlockStateFailed, err))
		}
		if err := e.Context.Transfer(db, caller, contractAddr, val, false, e.chainRules); err != nil {
			if undo != nil {
				db.GuillotineRevertUndo(undo, jLen, revLen, uAcc, uState)
			} else {
				db.GuillotineRevertMark(jLen, revLen)
			}
			panic(fmt.Errorf("%w: %w", ErrIntraBlockStateFailed, err))
		}
	}
	frameDepth := e.depth
	e.frameTrace.Dispatch(frameDepth)
	fn := h.directLen
	f := &h.frames[fn]
	f.prevCaller = h.caller
	f.prevAddr = h.addr
	f.prevAddrRaw = callerRaw
	f.prevAcct = h.curAcct
	f.prevValNonZero = h.valNonZero
	if h.valNonZero {
		f.prevVal = h.val
	}
	f.jLen = jLen
	f.revLen = revLen
	f.uAcc = uAcc
	f.uState = uState
	f.codeLen = len(req.InitCode)
	f.gas = req.Gas
	f.depth = frameDepth
	f.prevReadOnly = e.readOnly
	f.prevAddrMarkedNonRev = h.addrMarkedNonRev
	h.directLen = fn + 1

	if fn+1 > h.directPeak {
		h.directPeak = fn + 1
	}
	e.depth++
	e.readOnly = false
	h.caller = caller
	h.addr = contractAddr
	h.addrRaw = contractRaw
	h.curAcct = newAcct
	if !val.IsZero() {
		h.val = val
		h.valNonZero = true
	} else if h.valNonZero {
		h.val = uint256.Int{}
		h.valNonZero = false
	}
	h.addrMarkedNonRev = true
	return s.DirectCreatePrep{
		Mode:      1,
		Sender:    callerRaw,
		Recipient: contractRaw,
		Value:     req.Value,
	}
}

func (h *stateHost) FinishDirectCreate(code []byte) {
	db := h.e.IntraBlockState()
	undo := h.activeUndo()
	if db.GuillotineFinishCreateLastCode(h.addr, h.curAcct, code, undo) {
		h.CommitDirect(1)
		return
	}
	var canonical accounts.Code
	if len(code) > 0 {
		owned := make([]byte, len(code))
		copy(owned, code)
		canonical = accounts.Code{
			Hash:  h.internCodeHash(crypto.Keccak256Hash(owned)),
			Bytes: owned,
		}
	}
	if err := db.GuillotineFinishCreateCode(h.addr, h.curAcct, canonical, undo); err != nil {
		panic(fmt.Errorf("%w: %w", ErrIntraBlockStateFailed, err))
	}
	h.CommitDirect(1)
}

func (h *stateHost) CommitDirect(n int) {
	if n <= 0 {
		return
	}
	idx := h.directLen - int32(n)
	f := &h.frames[idx]
	h.caller = f.prevCaller
	h.addr = f.prevAddr
	h.addrRaw = f.prevAddrRaw
	h.curAcct = f.prevAcct
	if f.prevValNonZero {
		h.val = f.prevVal
		h.valNonZero = true
	} else if h.valNonZero {
		h.val = uint256.Int{}
		h.valNonZero = false
	}
	h.addrMarkedNonRev = f.prevAddrMarkedNonRev
	e := h.e
	e.readOnly = f.prevReadOnly
	e.depth -= n
	e.frameTrace.RecordNested(uint64(n))
	h.directLen = idx
}

func (h *stateHost) RevertDirect(innerCommits int) {
	total := innerCommits + 1
	idx := h.directLen - int32(total)
	f := &h.frames[idx]
	db := h.e.IntraBlockState()
	if h.txUndoActive {
		db.GuillotineRevertUndo(&h.txUndo, f.jLen, f.revLen, f.uAcc, f.uState)
	} else {
		db.GuillotineRevertMark(f.jLen, f.revLen)
	}
	h.caller = f.prevCaller
	h.addr = f.prevAddr
	h.addrRaw = f.prevAddrRaw
	h.curAcct = state.GuillotineAccount{}
	if f.prevValNonZero {
		h.val = f.prevVal
		h.valNonZero = true
	} else if h.valNonZero {
		h.val = uint256.Int{}
		h.valNonZero = false
	}
	h.addrMarkedNonRev = f.prevAddrMarkedNonRev
	e := h.e
	e.readOnly = f.prevReadOnly
	e.depth -= total
	e.frameTrace.RecordNested(uint64(total))
	h.directLen = idx
}

func (h *stateHost) UnwindDirect(baseDepth int, stack *s.HostStack) {
	cur := int(h.directLen)
	if cur <= baseDepth {
		return
	}
	if stack != nil && stack.Cancelled {
		for i := cur - 1; i >= baseDepth; i-- {
			f := &h.frames[i]
			stack.RecordAbortedFrame(f.codeLen, f.gas, f.depth)
		}
	}
	f := &h.frames[baseDepth]
	db := h.e.IntraBlockState()
	if h.txUndoActive {
		db.GuillotineRevertUndo(&h.txUndo, f.jLen, f.revLen, f.uAcc, f.uState)
	} else {
		db.GuillotineRevertMark(f.jLen, f.revLen)
	}
	h.caller = f.prevCaller
	h.addr = f.prevAddr
	h.addrRaw = f.prevAddrRaw
	h.curAcct = state.GuillotineAccount{}
	if f.prevValNonZero {
		h.val = f.prevVal
		h.valNonZero = true
	} else if h.valNonZero {
		h.val = uint256.Int{}
		h.valNonZero = false
	}
	h.addrMarkedNonRev = f.prevAddrMarkedNonRev
	e := h.e
	e.readOnly = f.prevReadOnly
	e.depth -= cur - baseDepth
	h.directLen = int32(baseDepth)
}

func (h *stateHost) WarmWithCodeHint(addr s.Address) (bool, int, [23]byte, uint8) {
	return h.e.IntraBlockState().GuillotineWarmWithCodeHint(h.internAddrPtr(&addr), h.activeUndo())
}

func (h *stateHost) ReadSlotPtr(addr *s.Address, key *s.Word, origOut, curOut *s.Word) int32 {
	var (
		a    accounts.Address
		acct state.GuillotineAccount
	)
	if addrEqPtr(addr, &h.addrRaw) {
		a = h.addr
		acct = h.curAcct
	} else {
		a = h.internAddrPtr(addr)
	}
	var k accounts.StorageKey
	p := (*[4]uint64)(unsafe.Pointer(key))
	if (p[0] | p[1] | p[2] | p[3]) == 0 {
		k = accounts.ZeroKey
	} else {
		idx := (uint(key[31]) ^ uint(key[0]) ^ (uint(key[30]) << 1)) & keyCacheMask
		e := &h.keyCache[idx]
		q := (*[4]uint64)(unsafe.Pointer(&e.raw))
		if e.key != accounts.NilKey && (p[0]^q[0])|(p[1]^q[1])|(p[2]^q[2])|(p[3]^q[3]) == 0 {
			k = e.key
		} else {
			k = h.internKeySlow(key, idx)
		}
	}
	orig, cur, warm, ok := h.e.intraBlockState.GuillotineReadSlotAcct(a, k, acct, h.activeUndo())
	if !ok {
		return -1
	}
	*origOut = orig
	*curOut = cur
	if warm {
		return 1
	}
	return 0
}

func (h *stateHost) ReadSlot(addr s.Address, key s.Word) (orig, cur s.Word, warm, ok bool) {
	rc := h.ReadSlotPtr(&addr, &key, &orig, &cur)
	if rc < 0 {
		return orig, cur, false, false
	}
	return orig, cur, rc != 0, true
}

func (h *stateHost) PublishPtr(addr *s.Address, changes []s.Change) bool {
	if h.e.readOnly {
		return false
	}
	if unsafe.Sizeof(state.GuillotineChange{}) != unsafe.Sizeof(s.Change{}) {
		panic("writeback change layout mismatch")
	}
	var (
		a          accounts.Address
		acct       state.GuillotineAccount
		markedNonR bool
	)
	if addrEqPtr(addr, &h.addrRaw) {
		a = h.addr
		acct = h.curAcct
		markedNonR = h.addrMarkedNonRev
	} else {
		a = h.internAddrPtr(addr)
	}
	d := h.e.intraBlockState
	batch := unsafe.Slice((*state.GuillotineChange)(unsafe.Pointer(unsafe.SliceData(changes))), len(changes))
	if len(changes) == 1 {
		var key1 [1]accounts.StorageKey
		kptr := &changes[0].Key
		p := (*[4]uint64)(unsafe.Pointer(kptr))
		if (p[0] | p[1] | p[2] | p[3]) == 0 {
			key1[0] = accounts.ZeroKey
		} else {
			idx := (uint(kptr[31]) ^ uint(kptr[0]) ^ (uint(kptr[30]) << 1)) & keyCacheMask
			e := &h.keyCache[idx]
			q := (*[4]uint64)(unsafe.Pointer(&e.raw))
			if e.key != accounts.NilKey && (p[0]^q[0])|(p[1]^q[1])|(p[2]^q[2])|(p[3]^q[3]) == 0 {
				key1[0] = e.key
			} else {
				key1[0] = h.internKeySlow(kptr, idx)
			}
		}
		return d.GuillotinePublishAcct(a, batch, key1[:], acct, markedNonR, h.activeUndo())
	}
	return h.publishMulti(d, a, batch, changes, acct, markedNonR)
}

//go:noinline
func (h *stateHost) publishMulti(d *state.IntraBlockState, a accounts.Address, batch []state.GuillotineChange, changes []s.Change, acct state.GuillotineAccount, markedNonR bool) bool {
	var keysBuf [8]accounts.StorageKey
	var keys []accounts.StorageKey
	if len(changes) <= len(keysBuf) {
		for i := range changes {
			keysBuf[i] = h.internKeyPtr(&changes[i].Key)
		}
		keys = keysBuf[:len(changes)]
	}
	return d.GuillotinePublishAcct(a, batch, keys, acct, markedNonR, h.activeUndo())
}

func (h *stateHost) Publish(addr s.Address, changes []s.Change) bool {
	return h.PublishPtr(&addr, changes)
}

func (h *stateHost) PublishLogs(recs []s.LogRecord, data []byte) {
	e := h.e
	if e.config.NoReceipts {
		return
	}
	d := e.IntraBlockState()
	undo := h.activeUndo()
	blockNum := hexutil.Uint64(e.Context.BlockNumber)
	for i := range recs {
		r := &recs[i]
		tc := int(r.TopicCount)
		dlen := int(r.DataLen)
		log := d.GuillotineAllocLog(r.Addr, tc, dlen, undo)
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
	if e.host != nil {
		e.releaseHost()
	}
	e.frameTrace.BeginAttempt()
}
func (e *EVM) EndFrameCount() [3]uint64 { return e.frameTrace.EndAttempt() }
func PublishFrameCount(a [3]uint64)     { s.PublishAttempt(a) }

func (e *EVM) RecordDependencyAbort() {
	var stack *s.HostStack
	if e.host != nil {
		stack = e.host.stack
	}
	cancelled := stack != nil && stack.Cancelled
	if cancelled {
		v := e.intraBlockState.Version()
		stack.Acknowledge(v.BlockNum, v.TxIndex, v.Incarnation, e.intraBlockState.DepTxIndex())
	}
	e.frameTrace.DependencyAbort(cancelled)
	if e.host != nil {
		e.releaseHost()
	}
}
