package vm

import (
	"errors"
	"math/big"

	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/core/state"
	"github.com/ethereum/go-ethereum/core/tracing"
	"github.com/ethereum/go-ethereum/core/types"
	s "github.com/ethereum/go-ethereum/core/vm/stateful"
	"github.com/holiman/uint256"
)

type stateHost struct {
	e *EVM
	c *Contract
}

func (h stateHost) Query(op int, a, b s.Address, k, v s.Word, n uint64, data []byte, topics []s.Word) (out s.Word, num uint64) {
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
		bal := new(uint256.Int).Set(d.GetBalance(a))
		fresh := d.IsNewContract(a)
		if a != b || fresh {
			d.SubBalance(a, bal, tracing.BalanceDecreaseSelfdestruct)
		}
		if a != b {
			d.AddBalance(b, bal, tracing.BalanceIncreaseSelfdestruct)
		}
		if fresh {
			d.SelfDestruct(a)
		}
	case s.Blockhash:
		if n < e.Context.BlockNumber.Uint64() && e.Context.BlockNumber.Uint64()-n <= 256 {
			out = e.Context.GetHash(n)
		}
	case s.Log:
		log := &types.Log{Address: a, Data: common.CopyBytes(data), BlockNumber: e.Context.BlockNumber.Uint64()}
		for _, t := range topics {
			log.Topics = append(log.Topics, t)
		}
		d.AddLog(log)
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

func (h stateHost) Call(m s.Message) (r s.Result) {
	e, c := h.e, h.c
	budget := NewGasBudget(m.Gas, 0)
	value := new(uint256.Int).SetBytes(m.Value[:])
	var err error
	var created common.Address
	save := e.frameRefund
	e.frameRefund = 0
	defer func() { e.frameRefund = save }()
	oldDelegate := e.evmcDelegate
	e.evmcDelegate = nil
	if m.Delegated {
		e.evmcDelegate = &m.CodeAddress
	}
	defer func() { e.evmcDelegate = oldDelegate }()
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
		r.Output, created, budget, err = e.Create2(c.Address(), m.Input, budget, value, new(uint256.Int).SetBytes(m.Salt[:]))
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
		if _, ok := e.StateDB.(*state.StateDB); !ok {
			panic("unsupported state hooks")
		}
		snapshot := e.StateDB.Snapshot()
		defer func() {
			if x := recover(); x != nil {
				e.StateDB.RevertToSnapshot(snapshot)
				panic(x)
			}
		}()
		prev := e.readOnly
		e.readOnly = prev || readOnly
		e.returnData = nil
		e.depth++
		defer func() { e.depth--; e.readOnly = prev }()
		x := e.Context
		t := s.Tx{Origin: e.Origin, Miner: x.Coinbase, Number: x.BlockNumber.Uint64(), Time: x.Time, Limit: x.GasLimit, Base: bigWord(x.BaseFee), Blob: bigWord(x.BlobBaseFee), Chain: bigWord(e.chainConfig.ChainID)}
		if x.Random != nil {
			t.Random = *x.Random
		}
		if e.GasPrice != nil {
			t.Price = e.GasPrice.Bytes32()
		}
		for _, v := range e.BlobHashes {
			t.Hashes = append(t.Hashes, v)
		}
		m := s.Message{Stack: &e.workerHosts, From: c.Caller(), To: c.Address(), Gas: gas, Depth: depth, Static: e.readOnly, Input: input}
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
		r = s.Execute(stateHost{e, c}, t, m, c.Code)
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
		return errors.New("EVMC undefined instruction")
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
		return errors.New("EVMC exceptional halt")
	default:
		panic("unhandled EVMC status")
	}
}

func (h stateHost) ReadSlot(a s.Address, k s.Word) (orig, cur s.Word, warm, ok bool) {
	db := h.e.StateDB.(*state.StateDB)
	warm = db.GuillotineWarmSlot(a, k)
	cur, orig = db.GetStateAndCommittedState(a, k)
	return orig, cur, warm, db.Error() == nil
}

func (h stateHost) Publish(a s.Address, changes []s.Change) bool {
	if h.e.readOnly {
		return false
	}
	db := h.e.StateDB.(*state.StateDB)
	for i := range changes {
		r := &changes[i]
		// Compare against the value returned by the same journaled SetState.
		// On mismatch the frame checkpoint rolls back this and all earlier batches.
		if db.SetState(a, r.Key, r.Value) != r.Expected || db.Error() != nil {
			return false
		}
	}
	return true
}
