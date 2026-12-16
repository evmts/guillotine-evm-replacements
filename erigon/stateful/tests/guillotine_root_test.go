package runtime

import (
	"bytes"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"runtime"
	"testing"

	"github.com/erigontech/erigon/common"
	"github.com/erigontech/erigon/execution/chain"
	"github.com/erigontech/erigon/execution/protocol/mdgas"
	"github.com/erigontech/erigon/execution/tracing"
	"github.com/erigontech/erigon/execution/types/accounts"
	"github.com/erigontech/erigon/execution/vm"
	"github.com/erigontech/erigon/execution/vm/evmtypes"
	s "github.com/erigontech/erigon/execution/vm/stateful"
	"github.com/holiman/uint256"
)

// A zero-value top-level call still runs the chain's transfer callback.
// Writes from that callback must be visible to the frame and reverted with it.
func TestGuillotineRootTransfer(t *testing.T) {
	denied := errors.New("transfer rejected")
	for _, tc := range []struct {
		name    string
		code    []byte
		reject  bool
		wantErr error
		want    uint64
	}{
		{"rejected", []byte{0x00}, true, denied, 0},
		{"success", []byte{0x5f, 0x54, 0x5f, 0x52, 0x60, 0x20, 0x5f, 0xf3}, false, nil, 41},
		{"revert", []byte{0x60, 0x2a, 0x5f, 0x55, 0x5f, 0x5f, 0xfd}, false, vm.ErrExecutionReverted, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg := newErigonOsakaCfg(t)
			addr := accounts.InternAddress(common.HexToAddress("0xaa55"))
			if err := cfg.State.CreateAccount(addr, true); err != nil {
				t.Fatal(err)
			}
			if err := cfg.State.SetCode(addr, tc.code, tracing.CodeChangeUnspecified); err != nil {
				t.Fatal(err)
			}
			e := NewEnv(cfg)
			rules := e.ChainRules()
			cfg.State.Prepare(rules, cfg.Origin, cfg.Coinbase, addr, vm.ActivePrecompiles(rules), nil)
			calls := 0
			e.Context.Transfer = func(db evmtypes.IntraBlockState, from, to accounts.Address, value uint256.Int, bailout bool, r *chain.Rules) error {
				calls++
				if from != cfg.Origin || to != addr || !value.IsZero() || !bailout || r != rules {
					t.Fatal("incorrect transfer context")
				}
				if tc.reject {
					return denied
				}
				return cfg.State.SetState(addr, accounts.ZeroKey, *uint256.NewInt(41))
			}
			gas := mdgas.SplitTxnGasLimit(cfg.GasLimit, 0, rules, false)
			out, left, _, err := e.Call(cfg.Origin, addr, nil, gas, uint256.Int{}, true)
			if calls != 1 || !errors.Is(err, tc.wantErr) {
				t.Fatalf("transfer calls=%d err=%v want=%v", calls, err, tc.wantErr)
			}
			if tc.wantErr == nil && (len(out) != 32 || out[31] != 41) {
				t.Fatalf("transfer write invisible to frame: %x", out)
			}
			val, err := cfg.State.GetState(addr, accounts.ZeroKey)
			if err != nil || !val.Eq(uint256.NewInt(tc.want)) {
				t.Fatalf("slot=%v err=%v want=%d", val, err, tc.want)
			}
			t.Logf("parity root-transfer %s gas=%d slot=%d", tc.name, left.Execution, val.Uint64())
		})
	}
}

// After 64 direct children the bridge has to reenter Go. The leaf sees
// different calldata, and the root reads its own only after the child returns.
func TestGuillotineRootReuse(t *testing.T) {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	for i, blob := range []bool{false, true, false, false} {
		cfg := newErigonOsakaCfg(t)
		var root accounts.Address
		for d := 0; d <= 65; d++ {
			addr := accounts.InternAddress(common.HexToAddress(fmt.Sprintf("0x%04x", 0xbb00+d)))
			if d == 0 {
				root = addr
			}
			// Write 0x55, CALL next contract with one byte, return its 64-byte result.
			code := fmt.Sprintf("60555f5360405f60015f5f61%04x5af15060405ff3", 0xbb01+d)
			if d == 0 {
				code = "60555f5360405f60015f5f61bb015af1505f3560405260605ff3"
			}
			if d == 65 {
				code = "5f495f525f3560205260405ff3"
			}
			b, err := hex.DecodeString(code)
			if err != nil {
				t.Fatal(err)
			}
			if err := cfg.State.CreateAccount(addr, true); err != nil {
				t.Fatal(err)
			}
			if err := cfg.State.SetCode(addr, b, tracing.CodeChangeUnspecified); err != nil {
				t.Fatal(err)
			}
		}
		e := NewEnv(cfg)
		want := make([]byte, 96)
		want[32], want[64] = 0x55, 0xaa
		if blob {
			e.BlobHashes = []common.Hash{{0: 1, 31: 42}}
			copy(want, e.BlobHashes[0][:])
		}
		rules := e.ChainRules()
		cfg.State.Prepare(rules, cfg.Origin, cfg.Coinbase, root, vm.ActivePrecompiles(rules), nil)
		gas := mdgas.SplitTxnGasLimit(cfg.GasLimit, 0, rules, false)
		out, left, _, err := e.Call(cfg.Origin, root, []byte{0xaa}, gas, uint256.Int{}, false)
		if err != nil || !bytes.Equal(out, want) {
			t.Fatalf("run=%d err=%v out=%x want=%x", i, err, out, want)
		}
		t.Logf("parity root-reuse run=%d gas=%d out=%x", i, left.Execution, out)
	}
}

// Use identical forwarding code so the root remains cached across 65 nested
// calls. The final child must reenter Go and fetch the current transaction.
func TestGuillotineRootFreshSlot(t *testing.T) {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	for run := 0; run < 2; run++ {
		cfg := newErigonOsakaCfg(t)
		cfg.BlockNumber += uint64(run)
		if run == 1 {
			for i := 0; i < s.HostStackPoolSlots; i++ {
				st := s.AcquireHostStackFor(uintptr(i) << 9)
				if st.PoolSlot() < 0 {
					t.Fatal("unexpected pool exhaustion")
				}
				defer s.ReleaseHostStack(st)
			}
		}
		root := accounts.InternAddress(common.HexToAddress("0xbc00"))
		for d := 0; d <= 65; d++ {
			addr := accounts.InternAddress(common.HexToAddress(fmt.Sprintf("0x%04x", 0xbc00+d)))
			// CALL address + 1 and return its two words.
			raw := "60405f5f5f5f306001015af15060405ff3"
			if d == 65 {
				raw = "435f523260205260405ff3"
			}
			code, err := hex.DecodeString(raw)
			if err != nil {
				t.Fatal(err)
			}
			if err := cfg.State.CreateAccount(addr, true); err != nil {
				t.Fatal(err)
			}
			if err := cfg.State.SetCode(addr, code, tracing.CodeChangeUnspecified); err != nil {
				t.Fatal(err)
			}
		}
		e := NewEnv(cfg)
		rules := e.ChainRules()
		cfg.State.Prepare(rules, cfg.Origin, cfg.Coinbase, root, vm.ActivePrecompiles(rules), nil)
		gas := mdgas.SplitTxnGasLimit(cfg.GasLimit, 0, rules, false)
		out, left, _, err := e.Call(cfg.Origin, root, []byte{0xab}, gas, uint256.Int{}, false)
		want := make([]byte, 64)
		binary.BigEndian.PutUint64(want[24:32], cfg.BlockNumber)
		orig := cfg.Origin.Value()
		copy(want[44:], orig[:])
		if err != nil || !bytes.Equal(out, want) {
			t.Fatalf("run=%d err=%v out=%x want=%x", run, err, out, want)
		}
		t.Logf("parity fresh-slot run=%d gas=%d out=%x", run, left.Execution, out)
	}
}

// A child's first access to the leaf survives RETURN but must be undone on
// REVERT. A pre-existing parent access survives either exit. Repeat the leaf
// call to exercise both a cold miss and a cached hit in the same execution.
func TestGuillotineWarmRollback(t *testing.T) {
	for _, prewarm := range []bool{false, true} {
		var remaining [2]uint64
		for i, exit := range []string{"f3", "fd"} {
			cfg := newErigonOsakaCfg(t)
			install := func(addr, code string) accounts.Address {
				t.Helper()
				a := accounts.InternAddress(common.HexToAddress(addr))
				b, err := hex.DecodeString(code)
				if err != nil {
					t.Fatal(err)
				}
				if err := cfg.State.CreateAccount(a, true); err != nil {
					t.Fatal(err)
				}
				if err := cfg.State.SetCode(a, b, tracing.CodeChangeUnspecified); err != nil {
					t.Fatal(err)
				}
				return a
			}
			const callLeaf = "5f5f5f5f5f61be015af1"
			const callChild = "5f5f5f5f5f61be025af1"
			install("0xbe01", "00")
			install("0xbe02", callLeaf+"505f5f"+exit)
			prefix := ""
			if prewarm {
				prefix = "61be013150"
			} // BALANCE, POP
			root := install("0xbe03", prefix+callChild+"5f52"+callLeaf+"602052"+callLeaf+"60405260605ff3")
			out, left, err := Call(root, nil, cfg)
			if err != nil || len(out) != 96 || out[31] != byte(1-i) || out[63] != 1 || out[95] != 1 {
				t.Fatalf("prewarm=%t exit=%s out=%x err=%v", prewarm, exit, out, err)
			}
			remaining[i] = uint64(left.Execution)
			t.Logf("parity warm rollback prewarm=%t exit=%s gas=%d out=%x", prewarm, exit, left.Execution, out)
		}
		want := uint64(2600 - 100)
		if prewarm {
			want = 0
		}
		if remaining[0] != remaining[1]+want {
			t.Fatalf("prewarm=%t RETURN=%d REVERT=%d want gas difference %d", prewarm, remaining[0], remaining[1], want)
		}
	}
}
