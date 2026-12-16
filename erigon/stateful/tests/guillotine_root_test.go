package runtime

import (
	"bytes"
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
