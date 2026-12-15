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
	"github.com/holiman/uint256"
)

var (
	zeroUint256      = new(uint256.Int)
	errEvmcUndefined = errors.New("EVMC undefined instruction")
	errEvmcHalt      = errors.New("EVMC exceptional halt")
)

type stateHost struct {
	e  *EVM
	c  *Contract
	db *state.StateDB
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
	e, c := h.e, h.c
	budget := NewGasBudget(m.Gas, 0)
	value := zeroUint256
	if m.Value != (s.Word{}) {
		var val uint256.Int
		val.SetBytes(m.Value[:])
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
			r.Output, budget, err = e.StaticCall(c.Address(), m.To, m.Input, budget)
		} else {
			r.Output, budget, err = e.Call(c.Address(), m.To, m.Input, budget, value)
		}
	case 1:
		r.Output, budget, err = e.DelegateCall(c.Caller(), c.Address(), m.CodeAddress, m.Input, budget, c.Value())
	case 2:
		r.Output, budget, err = e.CallCode(c.Address(), m.CodeAddress, m.Input, budget, value)
	case 3:
		r.Output, created, budget, err = e.Create(c.Address(), m.Input, budget, value)
	case 4:
		var salt uint256.Int
		salt.SetBytes(m.Salt[:])
		r.Output, created, budget, err = e.Create2(c.Address(), m.Input, budget, value, &salt)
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
		if !e.chainRules.IsCancun || e.chainRules.IsAmsterdam || e.Config.Tracer != nil || len(e.Config.ExtraEips) != 0 {
			panic("unsupported fork or trace configuration")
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
		prevC := h.c
		prevDB := h.db
		h.e = e
		h.c = c
		h.db = db
		defer func() {
			h.c = prevC
			h.db = prevDB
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
				Origin: e.Origin,
				Miner:  x.Coinbase,
				Number: x.BlockNumber.Uint64(),
				Time:   x.Time,
				Limit:  x.GasLimit,
				Base:   bigWord(x.BaseFee),
				Blob:   bigWord(x.BlobBaseFee),
				Chain:  bigWord(e.chainConfig.ChainID),
				Hashes: blobHashView(e.BlobHashes),
			}
			if x.Random != nil {
				t.Random = *x.Random
			}
			if e.GasPrice != nil {
				t.Price = e.GasPrice.Bytes32()
			}
		}
		m := s.Message{Stack: &e.workerHosts, From: c.Caller(), To: c.Address(), Gas: gas, Depth: depth, Static: e.readOnly, BorrowOutput: depth > 0 && !c.IsDeployment && e.Config.Tracer == nil, Input: input}
		if c.Value() != nil {
			m.Value = c.Value().Bytes32()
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

func (h *stateHost) AllowsBorrowedInput() bool {
	return h.e.Config.Tracer == nil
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
