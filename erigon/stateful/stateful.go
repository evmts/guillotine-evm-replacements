package vm

import (
	"errors"
	"unsafe"

	"github.com/erigontech/erigon/common"
	"github.com/erigontech/erigon/common/dbg"
	"github.com/erigontech/erigon/common/hexutil"
	"github.com/erigontech/erigon/execution/protocol/mdgas"
	"github.com/erigontech/erigon/execution/state"
	"github.com/erigontech/erigon/execution/tracing"
	"github.com/erigontech/erigon/execution/types/accounts"
	s "github.com/erigontech/erigon/execution/vm/stateful"
	"github.com/holiman/uint256"
)

var (
	errEvmcUndefined    = errors.New("EVMC undefined instruction")
	errEvmcHalt         = errors.New("EVMC exceptional halt")
	errWritebackFailure = errors.New("writeback failure")
)

type stateHost struct {
	e        *EVM
	c        Contract
	warmAddr s.Address
	warmKey  accounts.Address
	hasWarm  bool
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
			next.SetBytes(v[:])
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
		next.SetBytes(v[:])
		d.SetTransientState(a, k, next)
	default:
		panic("unrecognized EVMC operation")
	}
	return
}

func (h *stateHost) Call(m s.Message) (r s.Result) {
	e, c := h.e, h.c
	budget := mdgas.MdGas{Execution: m.Gas}
	var value uint256.Int
	if m.Value != (s.Word{}) {
		value.SetBytes(m.Value[:])
	}
	var dest accounts.Address
	if m.Kind == 0 {
		if h.hasWarm && m.To == h.warmAddr {
			dest = h.warmKey
		} else {
			dest = accounts.InternAddress(m.To)
		}
	} else if m.Kind < 3 {
		if h.hasWarm && m.CodeAddress == h.warmAddr {
			dest = h.warmKey
		} else {
			dest = accounts.InternAddress(m.CodeAddress)
		}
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
			r.Output, budget, _, err = e.StaticCall(c.Address(), dest, m.Input, budget)
		} else {
			r.Output, budget, _, err = e.Call(c.Address(), dest, m.Input, budget, value, false)
		}
	case 1:
		r.Output, budget, _, err = e.DelegateCall(c.Address(), c.Caller(), dest, m.Input, c.Value(), budget)
	case 2:
		r.Output, budget, _, err = e.CallCode(c.Address(), dest, m.Input, budget, value)
	case 3, 4:
		var salt *uint256.Int
		if m.Kind == 4 {
			var saltVal uint256.Int
			saltVal.SetBytes(m.Salt[:])
			salt = &saltVal
		}
		r.Output, created, budget, _, err = e.Create(c.Address(), m.Input, budget, value, salt, false)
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
		if !e.chainRules.IsCancun || e.chainRules.IsAmsterdam || len(e.config.ExtraEips) != 0 || e.config.NoRecursion || dbg.TraceDynamicGas || dbg.TraceInstructions && e.intraBlockState.Trace() || tr != nil && (tr.HasOpcodeHook() || tr.HasGasChangeHook() || tr.HasFaultHook()) {
			panic("unsupported fork or trace configuration")
		}
		if tr != nil && (tr.OnStorageChange != nil || tr.OnBalanceChange != nil || tr.OnNonceChange != nil || tr.OnNonceChangeV2 != nil || tr.OnCodeChange != nil || tr.OnCodeChangeV2 != nil) || e.IntraBlockState().GuillotineObservesStorage() || dbg.TraceTransactionIO {
			panic("unsupported state hooks")
		}
		db := e.IntraBlockState()
		jLen, revLen := db.GuillotineJournalMark()
		prev := e.readOnly
		e.readOnly = prev || readOnly
		e.returnData = nil
		e.depth++
		h := &e.host
		prevC := h.c
		h.e = e
		h.c = c
		defer func() {
			h.c = prevC
			e.depth--
			e.readOnly = prev
			if x := recover(); x != nil {
				db.GuillotineRevertMark(jLen, revLen)
				panic(x)
			}
		}()
		var t s.Tx
		if depth > 0 {
			t.Reuse = true
		} else {
			x := e.Context
			t = s.Tx{
				Origin: e.Origin.Value(),
				Miner:  x.Coinbase.Value(),
				Number: x.BlockNumber,
				Time:   x.Time,
				Limit:  x.GasLimit,
				Base:   x.BaseFee.Bytes32(),
				Blob:   x.BlobBaseFee.Bytes32(),
				Chain:  e.chainRules.ChainID.Bytes32(),
				Price:  e.GasPrice.Bytes32(),
				Hashes: blobHashView(e.BlobHashes),
			}
			if x.PrevRanDao != nil {
				t.Random = *x.PrevRanDao
			}
		}
		m := s.Message{Stack: &e.workerHosts, From: c.Caller().Value(), To: c.Address().Value(), Gas: gas.Execution, Depth: depth, Static: e.readOnly, BorrowOutput: depth > 0 && tr == nil, Input: input, Value: word256(c.Value())}
		if depth == 0 && tr == nil && e.txOutput != nil {
			m.OutputBuf = e.txOutput
			e.txOutput = nil
		}
		m.Revision = 12
		if e.chainRules.IsPrague {
			m.Revision = 13
		}
		if e.chainRules.IsOsaka {
			m.Revision = 14
		}
		m.CodeAddress = m.To
		if e.evmcDelegate != nil {
			m.CodeAddress = *e.evmcDelegate
		}
		r = s.Execute(h, t, m, c.Code)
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

func (h *stateHost) AllowsBorrowedInput() bool {
	return h.e.config.Tracer == nil
}

func (h *stateHost) WarmWithCodeHint(addr s.Address) (bool, int, [23]byte, uint8) {
	var a accounts.Address
	if h.hasWarm && addr == h.warmAddr {
		a = h.warmKey
	} else {
		a = accounts.InternAddress(addr)
		h.warmAddr = addr
		h.warmKey = a
		h.hasWarm = true
	}
	return h.e.IntraBlockState().GuillotineWarmWithCodeHint(a)
}

func (h *stateHost) ReadSlot(addr s.Address, key s.Word) (orig, cur s.Word, warm, ok bool) {
	a := h.c.Address()
	if addr != a.Value() {
		a = accounts.InternAddress(addr)
	}
	d := h.e.IntraBlockState()
	return d.GuillotineReadSlot(a, accounts.InternKey(key))
}

func (h *stateHost) Publish(addr s.Address, changes []s.Change) bool {
	if h.e.readOnly {
		return false
	}
	if unsafe.Sizeof(state.GuillotineChange{}) != unsafe.Sizeof(s.Change{}) {
		panic("writeback change layout mismatch")
	}
	a := h.c.Address()
	if addr != a.Value() {
		a = accounts.InternAddress(addr)
	}
	d := h.e.IntraBlockState()
	batch := unsafe.Slice((*state.GuillotineChange)(unsafe.Pointer(unsafe.SliceData(changes))), len(changes))
	return d.GuillotinePublish(a, batch)
}

func (e *EVM) BeginFrameCount()         { e.workerHosts.Cancelled = false; e.frameTrace.BeginAttempt() }
func (e *EVM) EndFrameCount() [3]uint64 { return e.frameTrace.EndAttempt() }
func PublishFrameCount(a [3]uint64)     { s.PublishAttempt(a) }

func (e *EVM) RecordDependencyAbort() {
	if e.workerHosts.Cancelled {
		v := e.intraBlockState.Version()
		e.workerHosts.Acknowledge(v.BlockNum, v.TxIndex, v.Incarnation, e.intraBlockState.DepTxIndex())
	}
	e.frameTrace.DependencyAbort(e.workerHosts.Cancelled)
	e.workerHosts.Cancelled = false
}
