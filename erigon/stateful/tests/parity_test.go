package runtime

import (
	"bytes"
	"encoding/hex"
	"fmt"
	"os"
	"sort"
	"strings"
	"testing"

	"github.com/erigontech/erigon/common"
	"github.com/erigontech/erigon/execution/protocol/mdgas"
	"github.com/erigontech/erigon/execution/state"
	"github.com/erigontech/erigon/execution/tracing"
	"github.com/erigontech/erigon/execution/types/accounts"
	"github.com/erigontech/erigon/execution/vm"
	"github.com/holiman/uint256"
)

type recordingStateWriter struct {
	entries []string
}

func (w *recordingStateWriter) UpdateAccountData(address accounts.Address, original, account *accounts.Account) error {
	w.entries = append(w.entries, fmt.Sprintf("acct:%x:n=%d:b=%s:ch=%x", address.Value(), account.Nonce, account.Balance.Hex(), account.CodeHash.Value()))
	return nil
}

func (w *recordingStateWriter) UpdateAccountCode(address accounts.Address, incarnation uint64, codeHash accounts.CodeHash, code []byte) error {
	w.entries = append(w.entries, fmt.Sprintf("code:%x:inc=%d:len=%d:ch=%x", address.Value(), incarnation, len(code), codeHash.Value()))
	return nil
}

func (w *recordingStateWriter) DeleteAccount(address accounts.Address, original *accounts.Account) error {
	w.entries = append(w.entries, fmt.Sprintf("del:%x", address.Value()))
	return nil
}

func (w *recordingStateWriter) WriteAccountStorage(address accounts.Address, incarnation uint64, key accounts.StorageKey, original, value uint256.Int) error {
	w.entries = append(w.entries, fmt.Sprintf("sto:%x:%x:%s->%s", address.Value(), key.Value(), original.Hex(), value.Hex()))
	return nil
}

func (w *recordingStateWriter) CreateContract(address accounts.Address) error {
	w.entries = append(w.entries, fmt.Sprintf("create:%x", address.Value()))
	return nil
}

func (w *recordingStateWriter) canonical() string {
	sort.Strings(w.entries)
	return strings.Join(w.entries, "|")
}

type highAddrPrecompile struct{}

func (highAddrPrecompile) RequiredGas(input []byte) uint64 { return 15 }
func (highAddrPrecompile) Run(input []byte) ([]byte, error) {
	out := make([]byte, 32)
	out[31] = 0x7e
	if len(input) > 0 {
		out[30] = input[0] ^ 0x55
	}
	return out, nil
}
func (highAddrPrecompile) Name() string { return "HIGH_ADDR_TEST" }

func newErigonOsakaCfg(tb testing.TB) *Config {
	tb.Helper()
	cfg := &Config{
		Origin:      accounts.InternAddress(common.HexToAddress("0x1234")),
		Coinbase:    accounts.ZeroAddress,
		GasLimit:    30_000_000,
		BlockNumber: 26_608_000,
		Time:        1760000000,
		State:       state.New(state.NewNoopReader()),
	}
	setDefaults(cfg)
	cfg.ChainConfig.OsakaTime = new(uint64)
	cfg.ChainConfig.AmsterdamTime = nil
	return cfg
}

// TestDifferentialStateParity checks stock vs Guillotine parity on Erigon IntraBlockState:
// - Cross-frame positive/negative refunds (commit & revert)
// - Multiple distinct initcodes (16KiB unsampled-byte diffs + >24KiB oversized initcode)
// - Nonempty return payloads (0B, 1B, 32B, 256B, 512B, 513B, 4096B)
// - Deep nested storage commit across depth 8 and depth 16
func TestDifferentialStateParity(t *testing.T) {
	// 1. Cross-frame refunds (parent sets 0->1, clears 1->0, child restores 0->1 via DELEGATECALL)
	{
		cfg := newErigonOsakaCfg(t)
		restoreCommit, _ := hex.DecodeString("60015f5560015f5260205ff3")
		restoreRevert, _ := hex.DecodeString("60015f5560025f5260205ffd")
		childCommit := common.HexToAddress("0xa001")
		childRevert := common.HexToAddress("0xa002")
		for _, pair := range []struct {
			a common.Address
			b []byte
		}{{childCommit, restoreCommit}, {childRevert, restoreRevert}} {
			ia := accounts.InternAddress(pair.a)
			if err := cfg.State.CreateAccount(ia, true); err != nil {
				t.Fatal(err)
			}
			if err := cfg.State.SetCode(ia, pair.b, tracing.CodeChangeUnspecified); err != nil {
				t.Fatal(err)
			}
		}

		for _, tc := range []struct {
			name   string
			target common.Address
			parent common.Address
		}{
			{"child-delegate-restore-commit", childCommit, common.HexToAddress("0xa010")},
			{"child-delegate-restore-revert", childRevert, common.HexToAddress("0xa011")},
		} {
			// In-tx 0->1->0 (+19900) then DELEGATECALL 0->1 (-19900 if commit)
			parentHex := fmt.Sprintf("60015f555f5f5560205f5f5f73%x5af45f525f5460205260405ff3", tc.target[:])
			pb, _ := hex.DecodeString(parentHex)
			pa := accounts.InternAddress(tc.parent)
			if err := cfg.State.CreateAccount(pa, true); err != nil {
				t.Fatal(err)
			}
			if err := cfg.State.SetCode(pa, pb, tracing.CodeChangeUnspecified); err != nil {
				t.Fatal(err)
			}
			refundBefore := cfg.State.GetRefund()
			out, left, err := Call(pa, nil, cfg)
			if err != nil || len(out) != 64 {
				t.Fatalf("%s failed: err=%v out=%x", tc.name, err, out)
			}
			refundDelta := cfg.State.GetRefund() - refundBefore
			sv, err := cfg.State.GetState(pa, accounts.InternKey(common.Hash{}))
			if err != nil {
				t.Fatal(err)
			}
			t.Logf("parity refund %s left=%d refund=%d slot=%d out=%x", tc.name, left.Execution, refundDelta, sv.Bytes32()[31], out)
		}
	}

	// 2. Multiple distinct initcodes (16KiB unsampled mid-byte diff + >24KiB oversized initcode)
	{
		cfg := newErigonOsakaCfg(t)
		for i := 0; i < 12; i++ {
			init := make([]byte, 16384)
			prefix, _ := hex.DecodeString("610008613fac5f3960085ff3")
			copy(init, prefix)
			init[8300] = byte(i + 1)
			rt, _ := hex.DecodeString(fmt.Sprintf("60%02x5f5260205ff3", i+1))
			copy(init[16300:], rt)

			deployedCode, addr, left, err := Create(init, cfg)
			if err != nil || !bytes.Equal(deployedCode, rt) {
				t.Fatalf("multi-initcode %d failed: err=%v code=%x want=%x", i, err, deployedCode, rt)
			}
			out, callLeft, err := Call(accounts.InternAddress(addr), nil, cfg)
			if err != nil || len(out) != 32 || out[31] != byte(i+1) {
				t.Fatalf("multi-initcode %d call failed: err=%v out=%x", i, err, out)
			}
			t.Logf("parity multi-initcode %d deployLeft=%d callLeft=%d val=%d", i, left.Execution, callLeft.Execution, out[31])
		}

		bigInit := make([]byte, 32768)
		prefix, _ := hex.DecodeString("610008617f005f3960085ff3")
		copy(bigInit, prefix)
		bigRt, _ := hex.DecodeString("60ef5f5260205ff3")
		copy(bigInit[0x7f00:], bigRt)
		deployedCode, addr, left, err := Create(bigInit, cfg)
		if err != nil || !bytes.Equal(deployedCode, bigRt) {
			t.Fatalf("oversized initcode failed: err=%v len=%d", err, len(deployedCode))
		}
		out, callLeft, err := Call(accounts.InternAddress(addr), nil, cfg)
		if err != nil || len(out) != 32 || out[31] != 0xef {
			t.Fatalf("oversized initcode call failed: err=%v out=%x", err, out)
		}
		t.Logf("parity big-initcode deployLeft=%d callLeft=%d val=%d", left.Execution, callLeft.Execution, out[31])
	}

	// 3. Nonempty returns across nested CALL: 0B, 1B, 32B, 256B, 512B, 513B, 4096B
	{
		cfg := newErigonOsakaCfg(t)
		for _, sz := range []int{0, 1, 32, 256, 512, 513, 4096} {
			var calleeHex string
			if sz == 0 {
				calleeHex = "5f5ff3"
			} else {
				calleeHex = fmt.Sprintf("60ab5f5360cd61%04x5361%04x5ff3", sz-1, sz)
			}
			cb, _ := hex.DecodeString(calleeHex)
			callee := common.HexToAddress(fmt.Sprintf("0xb%04x", sz))
			ic := accounts.InternAddress(callee)
			if err := cfg.State.CreateAccount(ic, true); err != nil {
				t.Fatal(err)
			}
			if err := cfg.State.SetCode(ic, cb, tracing.CodeChangeUnspecified); err != nil {
				t.Fatal(err)
			}

			callerHex := fmt.Sprintf("5f5f5f5f5f73%x5af1503d5f5f3e3d5ff3", callee[:])
			pb, _ := hex.DecodeString(callerHex)
			caller := common.HexToAddress(fmt.Sprintf("0xc%04x", sz))
			ip := accounts.InternAddress(caller)
			if err := cfg.State.CreateAccount(ip, true); err != nil {
				t.Fatal(err)
			}
			if err := cfg.State.SetCode(ip, pb, tracing.CodeChangeUnspecified); err != nil {
				t.Fatal(err)
			}

			out, left, err := Call(ip, nil, cfg)
			if err != nil || len(out) != sz {
				t.Fatalf("return sz=%d failed: err=%v len=%d", sz, err, len(out))
			}
			var first, last byte
			if sz > 0 {
				first, last = out[0], out[sz-1]
				if sz == 1 && first != 0xcd {
					t.Fatalf("return sz=1 bad byte: %x", first)
				} else if sz > 1 && (first != 0xab || last != 0xcd) {
					t.Fatalf("return sz=%d bad edges: first=%x last=%x", sz, first, last)
				}
			}
			t.Logf("parity nonempty-return sz=%d left=%d first=%d last=%d", sz, left.Execution, first, last)
		}
	}

	// 4. Deep nested storage commit across depth 8, depth 16 (inline) and depth 66 (crossing deep worker).
	for _, depth := range []int{8, 16, 66} {
		cfg := newErigonOsakaCfg(t)
		leafBytes, _ := hex.DecodeString("5f54600101805f555f5260205ff3")
		cur := common.HexToAddress(fmt.Sprintf("0xd%02x00", depth))
		ic := accounts.InternAddress(cur)
		if err := cfg.State.CreateAccount(ic, true); err != nil {
			t.Fatal(err)
		}
		if err := cfg.State.SetCode(ic, leafBytes, tracing.CodeChangeUnspecified); err != nil {
			t.Fatal(err)
		}
		leafAddr := ic
		for d := 1; d <= depth; d++ {
			callerHex := fmt.Sprintf("5f546001015f5560205f5f5f5f73%x5af15060205ff3", cur[:])
			cb, _ := hex.DecodeString(callerHex)
			next := common.HexToAddress(fmt.Sprintf("0xd%02x%02x", depth, d))
			in := accounts.InternAddress(next)
			if err := cfg.State.CreateAccount(in, true); err != nil {
				t.Fatal(err)
			}
			if err := cfg.State.SetCode(in, cb, tracing.CodeChangeUnspecified); err != nil {
				t.Fatal(err)
			}
			cur = next
		}
		rootAddr := accounts.InternAddress(cur)
		out, left, err := Call(rootAddr, nil, cfg)
		if err != nil || len(out) != 32 || out[31] != 1 {
			t.Fatalf("deep D%d failed: err=%v out=%x", depth, err, out)
		}
		lv, _ := cfg.State.GetState(leafAddr, accounts.InternKey(common.Hash{}))
		rv, _ := cfg.State.GetState(rootAddr, accounts.InternKey(common.Hash{}))
		if lv.Bytes32()[31] != 1 || rv.Bytes32()[31] != 1 {
			t.Fatalf("deep D%d slots leaf=%d root=%d", depth, lv.Bytes32()[31], rv.Bytes32()[31])
		}
		t.Logf("parity deep-storage D%d left=%d leaf=%d root=%d", depth, left.Execution, lv.Bytes32()[31], rv.Bytes32()[31])
	}

	// 5. Direct batched writeback hook invariants (GuillotineReadSlot / GuillotinePublish).
	{
		cfg := newErigonOsakaCfg(t)
		addr := accounts.InternAddress(common.HexToAddress("0xee01"))
		absent := accounts.InternAddress(common.HexToAddress("0xee02"))
		k0Raw := [32]byte{31: 0}
		k1Raw := [32]byte{31: 1}
		k0 := accounts.InternKey(k0Raw)
		k1 := accounts.InternKey(k1Raw)
		v1 := [32]byte{31: 0x11}
		v2 := [32]byte{31: 0x22}
		v3 := [32]byte{31: 0x33}
		if err := cfg.State.CreateAccount(addr, true); err != nil {
			t.Fatal(err)
		}
		orig, cur, warm, ok := cfg.State.GuillotineReadSlot(addr, k0)
		if !ok || warm || orig != ([32]byte{}) || cur != ([32]byte{}) {
			t.Fatalf("cold read mismatch: orig=%x cur=%x warm=%v ok=%v", orig, cur, warm, ok)
		}
		orig, cur, warm, ok = cfg.State.GuillotineReadSlot(addr, k0)
		if !ok || !warm || orig != ([32]byte{}) || cur != ([32]byte{}) {
			t.Fatalf("warm read mismatch: orig=%x cur=%x warm=%v ok=%v", orig, cur, warm, ok)
		}
		// Zero-to-zero publish on absent account must not create the account.
		if !cfg.State.GuillotinePublish(absent, []state.GuillotineChange{{Key: k0Raw}}) {
			t.Fatal("absent zero-write failed")
		}
		if exist, err := cfg.State.Exist(absent); err != nil || exist {
			t.Fatalf("absent zero-write created account: exist=%v err=%v", exist, err)
		}
		// Multi-slot publish commits both slots and preserves committed origin on dirty read.
		snap := cfg.State.PushSnapshot()
		if !cfg.State.GuillotinePublish(addr, []state.GuillotineChange{
			{Key: k0Raw, Expected: [32]byte{}, Value: v1},
			{Key: k1Raw, Expected: [32]byte{}, Value: v3},
		}) {
			t.Fatal("batch publish failed")
		}
		orig, cur, warm, ok = cfg.State.GuillotineReadSlot(addr, k0)
		if !ok || !warm || orig != ([32]byte{}) || cur != v1 {
			t.Fatalf("dirty read mismatch: orig=%x cur=%x warm=%v ok=%v", orig, cur, warm, ok)
		}
		// Expected mismatch must fail without mutating the slot.
		if cfg.State.GuillotinePublish(addr, []state.GuillotineChange{{Key: k0Raw, Expected: v2, Value: v3}}) {
			t.Fatal("mismatched expected value unexpectedly succeeded")
		}
		got0, err := cfg.State.GetState(addr, k0)
		if err != nil || got0.Bytes32() != v1 {
			t.Fatalf("mismatched publish mutated slot: %x err=%v", got0.Bytes32(), err)
		}
		cfg.State.RevertToSnapshot(snap, nil)
		cfg.State.PopSnapshot(snap)
		got0, _ = cfg.State.GetState(addr, k0)
		got1, _ := cfg.State.GetState(addr, k1)
		if got0.Bytes32() != ([32]byte{}) || got1.Bytes32() != ([32]byte{}) {
			t.Fatalf("snapshot revert failed after GuillotinePublish: %x %x", got0.Bytes32(), got1.Bytes32())
		}
		t.Logf("parity wb-hooks ok=1")
	}

	// 6. Borrowed nested return ownership: sequential CALL/STATICCALL(REVERT)/DELEGATECALL/CALLCODE
	// across 32B/48B/512B/513B + nested CREATE deploying <=512B code + OnExit tracer retention.
	{
		cfg := newErigonOsakaCfg(t)
		mkRet := func(tag byte, sz int, rev bool) []byte {
			op := "f3"
			if rev {
				op = "fd"
			}
			b, _ := hex.DecodeString(fmt.Sprintf("60%02x5f5360%02x61%04x5361%04x5f%s", tag, tag^0x5a, sz-1, sz, op))
			return b
		}
		aAddr := common.HexToAddress("0xf101")
		bAddr := common.HexToAddress("0xf102")
		cAddr := common.HexToAddress("0xf103")
		dAddr := common.HexToAddress("0xf104")
		for _, item := range []struct {
			addr common.Address
			code []byte
		}{
			{aAddr, mkRet(0xa1, 32, false)},
			{bAddr, mkRet(0xb2, 48, true)},
			{cAddr, mkRet(0xc3, 512, false)},
			{dAddr, mkRet(0xd4, 513, false)},
		} {
			ia := accounts.InternAddress(item.addr)
			if err := cfg.State.CreateAccount(ia, true); err != nil {
				t.Fatal(err)
			}
			if err := cfg.State.SetCode(ia, item.code, tracing.CodeChangeUnspecified); err != nil {
				t.Fatal(err)
			}
		}
		parentHex := fmt.Sprintf(
			"5f5f5f5f5f73%x5af15060205f5f3e"+
				"5f5f5f5f73%x5afa5060305f60203e"+
				"5f5f5f5f73%x5af4506102005f60503e"+
				"5f5f5f5f5f73%x5af2506102015f6102503e"+
				"6104515ff3",
			aAddr[:], bAddr[:], cAddr[:], dAddr[:],
		)
		parentBytes, _ := hex.DecodeString(parentHex)
		parent := accounts.InternAddress(common.HexToAddress("0xf110"))
		if err := cfg.State.CreateAccount(parent, true); err != nil {
			t.Fatal(err)
		}
		if err := cfg.State.SetCode(parent, parentBytes, tracing.CodeChangeUnspecified); err != nil {
			t.Fatal(err)
		}
		out, left, err := Call(parent, nil, cfg)
		if err != nil || len(out) != 1105 {
			t.Fatalf("borrow sibling sequence failed: err=%v len=%d", err, len(out))
		}
		if out[0] != 0xa1 || out[31] != (0xa1^0x5a) ||
			out[32] != 0xb2 || out[79] != (0xb2^0x5a) ||
			out[80] != 0xc3 || out[591] != (0xc3^0x5a) ||
			out[592] != 0xd4 || out[1104] != (0xd4^0x5a) {
			t.Fatalf("borrow sibling sequence corrupted edges")
		}
		t.Logf("parity borrow-siblings left=%d len=%d edges=%02x%02x%02x%02x", left.Execution, len(out), out[0], out[32], out[80], out[592])

		// Nested CREATE with inner STATICCALL deploying 8B runtime code, followed immediately by CALL returning 0xfe bytes.
		helperAddr := common.HexToAddress("0xf201")
		helperCode, _ := hex.DecodeString("6760425f5260205ff35f5260086018f3")
		overAddr := common.HexToAddress("0xf202")
		overCode, _ := hex.DecodeString("60fe5f5360fe601f5360205ff3")
		factoryAddr := common.HexToAddress("0xf210")
		factoryCode, _ := hex.DecodeString("6e60085f5f5f61f2015afa5060085ff35f52600f60115ff0805f525f5f5f5f5f61f2025af150602060205f5f845afa5060405ff3")
		for _, item := range []struct {
			addr common.Address
			code []byte
		}{
			{helperAddr, helperCode},
			{overAddr, overCode},
			{factoryAddr, factoryCode},
		} {
			ia := accounts.InternAddress(item.addr)
			if err := cfg.State.CreateAccount(ia, true); err != nil {
				t.Fatal(err)
			}
			if err := cfg.State.SetCode(ia, item.code, tracing.CodeChangeUnspecified); err != nil {
				t.Fatal(err)
			}
		}
		fout, fleft, ferr := Call(accounts.InternAddress(factoryAddr), nil, cfg)
		if ferr != nil || len(fout) != 64 || fout[63] != 0x42 {
			t.Fatalf("borrow create-retain failed: err=%v out=%x", ferr, fout)
		}
		deployed := accounts.InternAddress(common.BytesToAddress(fout[:32]))
		wantCode, _ := hex.DecodeString("60425f5260205ff3")
		if gotCode, err := cfg.State.GetCode(deployed); err != nil || !bytes.Equal(gotCode, wantCode) {
			t.Fatalf("deployed code clobbered: err=%v got=%x want=%x", err, gotCode, wantCode)
		}
		t.Logf("parity borrow-create-retain left=%d val=%d codelen=%d", fleft.Execution, fout[63], len(wantCode))

		// Erigon OnExit tracer retaining nested output slices directly without copying.
		var retained [][]byte
		cfg.EVMConfig.Tracer = &tracing.Hooks{
			OnExit: func(depth int, output []byte, gasUsed uint64, err error, reverted bool) {
				retained = append(retained, output)
			},
		}
		tout, tleft, terr := Call(parent, nil, cfg)
		if terr != nil || len(tout) != 1105 || len(retained) != 5 {
			t.Fatalf("tracer OnExit failed: err=%v len=%d frames=%d", terr, len(tout), len(retained))
		}
		// Verify all 5 frames (4 nested + root) retained their exact bytes across the entire tx.
		wantLens := []int{32, 48, 512, 513, 1105}
		wantTags := []byte{0xa1, 0xb2, 0xc3, 0xd4, 0xa1}
		for i, wl := range wantLens {
			got := retained[i]
			if len(got) != wl || got[0] != wantTags[i] {
				t.Fatalf("tracer retained frame %d corrupted: len=%d want=%d first=%x want=%x", i, len(got), wl, got[0], wantTags[i])
			}
			if i < 4 && got[wl-1] != (wantTags[i]^0x5a) {
				t.Fatalf("tracer retained frame %d tail corrupted: got=%x want=%x", i, got[wl-1], wantTags[i]^0x5a)
			}
		}
		// Run a second tx (which invokes Prepare and overwrites inline buffers); nested frames 0..3 must remain intact.
		_, _, _ = Call(accounts.InternAddress(overAddr), nil, cfg)
		for i := 0; i < 4; i++ {
			wl := wantLens[i]
			got := retained[i]
			if len(got) != wl || got[0] != wantTags[i] || got[wl-1] != (wantTags[i]^0x5a) {
				t.Fatalf("tracer retained nested frame %d corrupted after next tx: len=%d first=%x last=%x", i, len(got), got[0], got[wl-1])
			}
		}
		t.Logf("parity tracer-onexit-retain left=%d frames=%d", tleft.Execution, len(retained))
	}

	// 7. Nested non-empty calldata across contract echo (68B), precompiles (0x04 identity + 0x02 sha256),
	// and OnEnter tracer retaining input slices across subsequent memory overwrites.
	{
		cfg := newErigonOsakaCfg(t)
		echoAddr := common.HexToAddress("0xf301")
		echoCode, _ := hex.DecodeString("365f5f37365ff3")
		ie := accounts.InternAddress(echoAddr)
		if err := cfg.State.CreateAccount(ie, true); err != nil {
			t.Fatal(err)
		}
		if err := cfg.State.SetCode(ie, echoCode, tracing.CodeChangeUnspecified); err != nil {
			t.Fatal(err)
		}
		// Parent writes 68B pattern at mem[0..68], calls echoAddr (ret->mem[128..196]),
		// calls identity precompile 0x04 with 64B (ret->mem[196..260]),
		// calls sha256 precompile 0x02 with 64B (ret->mem[260..292]),
		// overwrites mem[0] with 0xee, then returns mem[128..292] (164 bytes).
		callerHex := fmt.Sprintf(
			"60425f536099604353"+
				"6044608060445f5f73%x5af150"+
				"604060c460405f60045afa50"+
				"602061010460405f60025afa50"+
				"60ee5f53"+
				"60a46080f3",
			echoAddr[:],
		)
		callerCode, _ := hex.DecodeString(callerHex)
		callerAddr := accounts.InternAddress(common.HexToAddress("0xf310"))
		if err := cfg.State.CreateAccount(callerAddr, true); err != nil {
			t.Fatal(err)
		}
		if err := cfg.State.SetCode(callerAddr, callerCode, tracing.CodeChangeUnspecified); err != nil {
			t.Fatal(err)
		}
		out, left, err := Call(callerAddr, nil, cfg)
		if err != nil || len(out) != 164 || out[0] != 0x42 || out[67] != 0x99 || out[68] != 0x42 {
			t.Fatalf("borrowed-input parity failed: err=%v len=%d out=%x", err, len(out), out)
		}
		t.Logf("parity borrow-calldata left=%d len=%d sha0=%02x", left.Execution, len(out), out[132])

		// Verify OnEnter tracer receives owned input copies (unaffected when parent overwrites mem[0]=0xee).
		var entered [][]byte
		cfg.EVMConfig.Tracer = &tracing.Hooks{
			OnEnter: func(depth int, typ byte, from accounts.Address, to accounts.Address, precompile bool, input []byte, gas uint64, value uint256.Int, code []byte) {
				if depth > 0 {
					entered = append(entered, input)
				}
			},
		}
		tout, tleft, terr := Call(callerAddr, nil, cfg)
		if terr != nil || len(tout) != 164 || len(entered) != 3 {
			t.Fatalf("tracer OnEnter failed: err=%v len=%d calls=%d", terr, len(tout), len(entered))
		}
		if len(entered[0]) != 68 || entered[0][67] != 0x99 || len(entered[1]) != 64 || len(entered[2]) != 64 {
			t.Fatalf("tracer OnEnter bad lens: %d %d %d", len(entered[0]), len(entered[1]), len(entered[2]))
		}
		if os.Getenv("BENCH_MODE") == "guillotine" && entered[0][0] != 0x42 {
			t.Fatalf("guillotine tracer OnEnter aliased parent memory: got %x want 42", entered[0][0])
		}
		t.Logf("parity tracer-onenter-calldata left=%d calls=%d", tleft.Execution, len(entered))
	}

	// 8. Direct C-stack nested calls: grandchild commit -> middle revert, post-child SLOAD draining
	// pending WB+commits, child INVALID halt gas burn, and >256KiB C code-buffer heap overflow.
	{
		cfg := newErigonOsakaCfg(t)
		gcAddr := common.HexToAddress("0xf401")
		midRevAddr := common.HexToAddress("0xf402")
		okChildAddr := common.HexToAddress("0xf403")
		haltAddr := common.HexToAddress("0xf404")
		rootAddr := common.HexToAddress("0xf410")

		gcCode, _ := hex.DecodeString("60555f5560555f5260205ff3")
		midRevCode, _ := hex.DecodeString(fmt.Sprintf("60335f555f5f5f5f5f73%x5af1505f5ffd", gcAddr[:]))
		okChildCode, _ := hex.DecodeString("60775f5560775f5260205ff3")
		haltCode, _ := hex.DecodeString("60995f55fe")
		rootHex := fmt.Sprintf(
			"60115f55"+
				"5f5f5f5f5f73%x5af15f52"+
				"5f5f5f5f5f73%x5af150"+
				"5f54602052"+
				"5f5f5f5f5f73%x61c350f1604052"+
				"60605ff3",
			midRevAddr[:], okChildAddr[:], haltAddr[:],
		)
		rootCode, _ := hex.DecodeString(rootHex)
		for _, item := range []struct {
			addr common.Address
			code []byte
		}{
			{gcAddr, gcCode},
			{midRevAddr, midRevCode},
			{okChildAddr, okChildCode},
			{haltAddr, haltCode},
			{rootAddr, rootCode},
		} {
			ia := accounts.InternAddress(item.addr)
			if err := cfg.State.CreateAccount(ia, true); err != nil {
				t.Fatal(err)
			}
			if err := cfg.State.SetCode(ia, item.code, tracing.CodeChangeUnspecified); err != nil {
				t.Fatal(err)
			}
		}
		out, left, err := Call(accounts.InternAddress(rootAddr), nil, cfg)
		if err != nil || len(out) != 96 || out[31] != 0 || out[63] != 0x11 || out[95] != 0 {
			t.Fatalf("direct nested revert/sload/halt failed: err=%v out=%x", err, out)
		}
		zeroKey := accounts.InternKey(common.Hash{})
		slotByte := func(a common.Address) byte {
			v, e := cfg.State.GetState(accounts.InternAddress(a), zeroKey)
			if e != nil {
				t.Fatal(e)
			}
			return byte(v.Uint64())
		}
		if got := slotByte(gcAddr); got != 0 {
			t.Fatalf("reverted grandchild leaked storage: %x", got)
		}
		if got := slotByte(midRevAddr); got != 0 {
			t.Fatalf("reverted mid child leaked storage: %x", got)
		}
		if got := slotByte(okChildAddr); got != 0x77 {
			t.Fatalf("committed child lost storage: %x", got)
		}
		if got := slotByte(haltAddr); got != 0 {
			t.Fatalf("halted child leaked storage: %x", got)
		}
		t.Logf("parity direct-nested-edge left=%d root=%x ok=%x gc=%x halt=%x", left.Execution, out[63], slotByte(okChildAddr), slotByte(gcAddr), slotByte(haltAddr))

		pad24 := func(prefix []byte) []byte {
			b := make([]byte, 24576)
			copy(b, prefix)
			return b
		}
		leaf, _ := hex.DecodeString("5f54600101805f555f5260205ff3")
		cur := common.HexToAddress("0xf500")
		ic := accounts.InternAddress(cur)
		_ = cfg.State.CreateAccount(ic, true)
		_ = cfg.State.SetCode(ic, pad24(leaf), tracing.CodeChangeUnspecified)
		for d := 1; d <= 12; d++ {
			cb, _ := hex.DecodeString(fmt.Sprintf("5f546001015f5560205f5f5f5f73%x5af15060205ff3", cur[:]))
			next := common.HexToAddress(fmt.Sprintf("0xf5%02x", d))
			in := accounts.InternAddress(next)
			_ = cfg.State.CreateAccount(in, true)
			_ = cfg.State.SetCode(in, pad24(cb), tracing.CodeChangeUnspecified)
			cur = next
		}
		o2, l2, e2 := Call(accounts.InternAddress(cur), nil, cfg)
		if e2 != nil || len(o2) != 32 || o2[31] != 1 {
			t.Fatalf("direct 12x24KiB overflow failed: err=%v out=%x", e2, o2)
		}
		t.Logf("parity direct-24k-d12 left=%d val=%d", l2.Execution, o2[31])

		// Cached-slot SSTORE immediately after direct STATICCALL (root and nested) must
		// commit the static frame before publishing the caller's deferred writeback.
		staticLeafAddr := common.HexToAddress("0xf601")
		midStaticAddr := common.HexToAddress("0xf602")
		rootNestedStaticAddr := common.HexToAddress("0xf603")
		rootDirectStaticAddr := common.HexToAddress("0xf604")
		staticLeafCode, _ := hex.DecodeString("60335f5260205ff3")
		midStaticCode, _ := hex.DecodeString(fmt.Sprintf("5f5460205f5f5f73%x5afa506001015f5560205ff3", staticLeafAddr[:]))
		rootNestedStaticCode, _ := hex.DecodeString(fmt.Sprintf("5f5460205f5f5f73%x5afa5060205f5f5f5f73%x5af1506005015f5560205ff3", staticLeafAddr[:], midStaticAddr[:]))
		rootDirectStaticCode, _ := hex.DecodeString(fmt.Sprintf("5f5460205f5f5f73%x5afa506007015f5560205ff3", staticLeafAddr[:]))
		for _, item := range []struct {
			addr common.Address
			code []byte
		}{
			{staticLeafAddr, staticLeafCode},
			{midStaticAddr, midStaticCode},
			{rootNestedStaticAddr, rootNestedStaticCode},
			{rootDirectStaticAddr, rootDirectStaticCode},
		} {
			ia := accounts.InternAddress(item.addr)
			_ = cfg.State.CreateAccount(ia, true)
			_ = cfg.State.SetCode(ia, item.code, tracing.CodeChangeUnspecified)
		}
		o3, l3, e3 := Call(accounts.InternAddress(rootDirectStaticAddr), nil, cfg)
		if e3 != nil || len(o3) != 32 || o3[31] != 0x33 || slotByte(rootDirectStaticAddr) != 7 {
			t.Fatalf("root cached SSTORE after direct STATICCALL failed: err=%v out=%x slot=%x", e3, o3, slotByte(rootDirectStaticAddr))
		}
		o4, l4, e4 := Call(accounts.InternAddress(rootNestedStaticAddr), nil, cfg)
		if e4 != nil || len(o4) != 32 || o4[31] != 0x33 || slotByte(midStaticAddr) != 1 || slotByte(rootNestedStaticAddr) != 5 {
			t.Fatalf("nested cached SSTORE after direct STATICCALL failed: err=%v out=%x mid=%x root=%x", e4, o4, slotByte(midStaticAddr), slotByte(rootNestedStaticAddr))
		}
		t.Logf("parity direct-static-sstore left=%d,%d root=%d mid=%d nested=%d", l3.Execution, l4.Execution, slotByte(rootDirectStaticAddr), slotByte(midStaticAddr), slotByte(rootNestedStaticAddr))

		// Coalesced LOG batching: parent log + reverting child logs + committing child logs
		// + 18-log inline overflow + >2 KiB large log fallback + inline exit LOG0.
		logRevAddr := common.HexToAddress("0xf701")
		logOkAddr := common.HexToAddress("0xf702")
		logRootAddr := common.HexToAddress("0xf703")
		logRevCode, _ := hex.DecodeString("60aa60205fa160bb60205fa15f5ffd")
		logOkCode, _ := hex.DecodeString("60cc5f52601160205fa16033602260205fa200")
		var logRootBuf strings.Builder
		fmt.Fprintf(&logRootBuf, "61dead5f52600160205fa15f5f5f5f5f73%x5af1505f5f5f5f5f73%x5af150", logRevAddr[:], logOkAddr[:])
		for i := 0; i < 18; i++ {
			fmt.Fprintf(&logRootBuf, "60%02x60205fa1", 0x40+i)
		}
		logRootBuf.WriteString("60996109c45fa161beef5f5260205fa000")
		logRootCode, _ := hex.DecodeString(logRootBuf.String())
		for _, item := range []struct {
			addr common.Address
			code []byte
		}{
			{logRevAddr, logRevCode},
			{logOkAddr, logOkCode},
			{logRootAddr, logRootCode},
		} {
			ia := accounts.InternAddress(item.addr)
			_ = cfg.State.CreateAccount(ia, true)
			_ = cfg.State.SetCode(ia, item.code, tracing.CodeChangeUnspecified)
		}
		logsBefore := len(cfg.State.Logs())
		_, l5, e5 := Call(accounts.InternAddress(logRootAddr), nil, cfg)
		if e5 != nil {
			t.Fatalf("coalesced log batch failed: %v", e5)
		}
		emitted := cfg.State.Logs()[logsBefore:]
		if len(emitted) != 23 {
			t.Fatalf("expected 23 logs, got %d", len(emitted))
		}
		var logSig uint64
		for idx, lg := range emitted {
			logSig = logSig*131 + uint64(idx+1) + uint64(lg.Address[19]) + uint64(len(lg.Topics))*17 + uint64(len(lg.Data))*31
			for _, tp := range lg.Topics {
				logSig = logSig*37 + uint64(tp[31])
			}
			if len(lg.Data) >= 32 {
				logSig = logSig*41 + uint64(lg.Data[30])<<8 + uint64(lg.Data[31])
			}
		}
		t.Logf("parity direct-log-batch left=%d n=%d sig=%x", l5.Execution, len(emitted), logSig)

		// C-side warm-address cache rollback on revert + warm hit on repeat calls.
		warmTgtAddr := common.HexToAddress("0xf801")
		warmRevAddr := common.HexToAddress("0xf802")
		warmRootAddr := common.HexToAddress("0xf803")
		warmTgtCode, _ := hex.DecodeString("60425f5260205ff3")
		warmRevCode, _ := hex.DecodeString(fmt.Sprintf("60205f5f5f5f73%x5af1505f5ffd", warmTgtAddr[:]))
		warmRootCode, _ := hex.DecodeString(fmt.Sprintf(
			"5f5f5f5f5f73%x5af15060205f5f5f5f73%x5af15060205f5f5f5f73%x5af15060205f5f5f5f73%x5af15060205ff3",
			warmRevAddr[:], warmTgtAddr[:], warmTgtAddr[:], warmTgtAddr[:],
		))
		for _, item := range []struct {
			addr common.Address
			code []byte
		}{
			{warmTgtAddr, warmTgtCode},
			{warmRevAddr, warmRevCode},
			{warmRootAddr, warmRootCode},
		} {
			ia := accounts.InternAddress(item.addr)
			_ = cfg.State.CreateAccount(ia, true)
			_ = cfg.State.SetCode(ia, item.code, tracing.CodeChangeUnspecified)
		}
		o6, l6, e6 := Call(accounts.InternAddress(warmRootAddr), nil, cfg)
		if e6 != nil || len(o6) != 32 || o6[31] != 0x42 {
			t.Fatalf("warm revert/repeat failed: err=%v out=%x", e6, o6)
		}
		t.Logf("parity direct-warm-revert left=%d val=%x", l6.Execution, o6[31])
	}

	// 9. External outer snapshot + RevertToSnapshot across committed root Call
	// (storage, access list, refund, logs, and nested CREATE must all roll back).
	{
		cfg := newErigonOsakaCfg(t)
		inner := "6008600a5f3960085ff3602a5f5260205ff3"
		// Set slot 0 -> 1 -> 0 (+19900 refund), set slot 1 -> 0xab, emit LOG1, deploy child via CREATE, return child addr.
		rootHex := "60015f555f5f5560ab60015560cc60205fa1601260235f3960125f5ff05f5260205ff3" + inner
		rootCode, _ := hex.DecodeString(rootHex)
		rootAddr := accounts.InternAddress(common.HexToAddress("0xf901"))
		_ = cfg.State.CreateAccount(rootAddr, true)
		_ = cfg.State.SetCode(rootAddr, rootCode, tracing.CodeChangeUnspecified)

		vmenv := NewEnv(cfg)
		rules := vmenv.ChainRules()
		cfg.State.Prepare(rules, cfg.Origin, cfg.Coinbase, rootAddr, vm.ActivePrecompiles(rules), nil)
		outerSnap := cfg.State.PushSnapshot()
		refundBefore := cfg.State.GetRefund()
		logsBefore := len(cfg.State.Logs())
		out, left, _, err := vmenv.Call(cfg.Origin, rootAddr, nil, mdgas.SplitTxnGasLimit(cfg.GasLimit, 0, rules, false), cfg.Value, false)
		if err != nil || len(out) != 32 {
			t.Fatalf("outer-snap call failed: err=%v out=%x", err, out)
		}
		deployed := accounts.InternAddress(common.BytesToAddress(out))
		k1 := accounts.InternKey(common.Hash{31: 1})
		if v, _ := cfg.State.GetState(rootAddr, k1); v.Uint64() != 0xab {
			t.Fatalf("outer-snap pre-revert slot1=%d", v.Uint64())
		}
		if !cfg.State.AddressInAccessList(deployed) || cfg.State.GetRefund() <= refundBefore || len(cfg.State.Logs()) != logsBefore+1 {
			t.Fatalf("outer-snap pre-revert state missing: al=%v refund=%d logs=%d", cfg.State.AddressInAccessList(deployed), cfg.State.GetRefund(), len(cfg.State.Logs()))
		}
		cfg.State.RevertToSnapshot(outerSnap, nil)
		cfg.State.PopSnapshot(outerSnap)
		if v, _ := cfg.State.GetState(rootAddr, k1); !v.IsZero() {
			t.Fatalf("outer-snap revert leaked slot1=%d", v.Uint64())
		}
		if exists, _ := cfg.State.Exist(deployed); exists {
			t.Fatalf("outer-snap revert leaked deployed contract")
		}
		if cfg.State.AddressInAccessList(deployed) {
			t.Fatalf("outer-snap revert leaked access list")
		}
		if cfg.State.GetRefund() != refundBefore || len(cfg.State.Logs()) != logsBefore {
			t.Fatalf("outer-snap revert leaked refund/logs: refund=%d/%d logs=%d/%d", cfg.State.GetRefund(), refundBefore, len(cfg.State.Logs()), logsBefore)
		}
		t.Logf("parity outer-snapshot-revert left=%d refund=%d logs=%d", left.Execution, cfg.State.GetRefund(), len(cfg.State.Logs()))
	}

	// 10. Interleaved txUndo + ibs.journal LIFO revert (direct SSTORE -> fallback ETH value CALL
	// + CREATE + LOG -> middle revert -> sibling commit + FinalizeTx StateWriter diff) and root revert.
	{
		for _, rootRevert := range []bool{false, true} {
			cfg := newErigonOsakaCfg(t)
			valSink := common.HexToAddress("0xfa01")
			gcAddr := common.HexToAddress("0xfa02")
			midAddr := common.HexToAddress("0xfa03")
			sibAddr := common.HexToAddress("0xfa04")
			rootAddr := common.HexToAddress("0xfa10")

			// valSink (called with 5 wei -> forces fallback Host.Call -> ibs.journal): writes slot 0=0x22, returns.
			valSinkCode, _ := hex.DecodeString("60225f5500")
			// gcAddr (direct call after fallback): writes slot 0=0x33, emits LOG1, deploys 1B STOP via CREATE.
			gcCode, _ := hex.DecodeString("60335f5560aa60205fa16360015ff35f526004601c5ff05000")
			// midAddr: writes slot 0=0x11 (txUndo), sends 5 wei to valSink (ibs.journal), calls gcAddr (txUndo), then REVERTS!
			midCode, _ := hex.DecodeString(fmt.Sprintf(
				"60115f555f5f5f5f600573%x5af1505f5f5f5f5f73%x5af1505f5ffd",
				valSink[:], gcAddr[:],
			))
			// sibAddr: writes slot 0=0x44, slot 1=0x55, emits LOG1, calls identity precompile 0x04, returns.
			sibCode, _ := hex.DecodeString("60445f55605560015560bb60205fa1602a5f5260205f60205f60045afa5060205ff3")
			stopOp := "f3"
			if rootRevert {
				stopOp = "fd"
			}
			// rootAddr: writes slot 0=0x09, calls midAddr (reverts), calls sibAddr (commits), returns/reverts.
			rootCode, _ := hex.DecodeString(fmt.Sprintf(
				"60095f555f5f5f5f5f73%x5af15060205f5f5f5f73%x5af15060205f%s",
				midAddr[:], sibAddr[:], stopOp,
			))
			for _, item := range []struct {
				addr common.Address
				code []byte
			}{
				{valSink, valSinkCode},
				{gcAddr, gcCode},
				{midAddr, midCode},
				{sibAddr, sibCode},
				{rootAddr, rootCode},
			} {
				ia := accounts.InternAddress(item.addr)
				_ = cfg.State.CreateAccount(ia, true)
				_ = cfg.State.SetCode(ia, item.code, tracing.CodeChangeUnspecified)
			}
			_ = cfg.State.SetBalance(accounts.InternAddress(midAddr), *uint256.NewInt(100), 0)
			// Finalize setup cleanly so FinalizeTx below reflects strictly this tx's mutations.
			rules := NewEnv(cfg).ChainRules()
			if err := cfg.State.FinalizeTx(rules, state.NewNoopWriter()); err != nil {
				t.Fatal(err)
			}
			cfg.State.ResetLogs()

			out, left, err := Call(accounts.InternAddress(rootAddr), nil, cfg)
			if (err != nil) != rootRevert {
				t.Fatalf("interleaved rootRevert=%v err=%v", rootRevert, err)
			}
			if !rootRevert && (len(out) != 32 || out[31] != 0x2a) {
				t.Fatalf("interleaved commit bad out=%x", out)
			}
			sw := &recordingStateWriter{}
			if fErr := cfg.State.FinalizeTx(rules, sw); fErr != nil {
				t.Fatal(fErr)
			}
			t.Logf("parity interleaved-lifo rev=%v left=%d logs=%d sw=%s", rootRevert, left.Execution, len(cfg.State.Logs()), sw.canonical())
		}
	}

	// 11. Undo buffer overflow (>128 cold access-list entries + >64 storage writes in one tx),
	// verifying both commit and revert against stock plus FinalizeTx StateWriter output.
	{
		for _, rev := range []bool{false, true} {
			cfg := newErigonOsakaCfg(t)
			stopOp := "f3"
			if rev {
				stopOp = "fd"
			}
			// Loop i = 150 down to 1: SSTORE(i, i^0x5a).
			code, _ := hex.DecodeString("60965b80605a18815560019003806002575060205f" + stopOp)
			addr := accounts.InternAddress(common.HexToAddress("0xfb01"))
			_ = cfg.State.CreateAccount(addr, true)
			_ = cfg.State.SetCode(addr, code, tracing.CodeChangeUnspecified)
			rules := NewEnv(cfg).ChainRules()
			_ = cfg.State.FinalizeTx(rules, state.NewNoopWriter())

			_, left, err := Call(addr, nil, cfg)
			if (err != nil) != rev {
				t.Fatalf("undo-overflow rev=%v err=%v", rev, err)
			}
			for i := 1; i <= 150; i++ {
				v, _ := cfg.State.GetState(addr, accounts.InternKey(common.Hash{31: byte(i)}))
				want := uint64(i ^ 0x5a)
				if rev {
					want = 0
				}
				if v.Uint64() != want {
					t.Fatalf("undo-overflow rev=%v slot=%d got=%d want=%d", rev, i, v.Uint64(), want)
				}
			}
			sw := &recordingStateWriter{}
			if fErr := cfg.State.FinalizeTx(rules, sw); fErr != nil {
				t.Fatal(fErr)
			}
			t.Logf("parity undo-overflow rev=%v left=%d swlen=%d", rev, left.Execution, len(sw.entries))
		}
	}

	// 12. Custom SetPrecompiles override at a high non-zero-prefix address (root + nested CALL).
	{
		cfg := newErigonOsakaCfg(t)
		highRaw := common.HexToAddress("0x1234567890abcdef1234567890abcdef12345678")
		highAddr := accounts.InternAddress(highRaw)
		// Put contract code at highAddr too, so if precompile filter wrongly skipped custom
		// precompile dispatch, it would execute bytecode returning 0x11 instead of 0x7e.
		decoyCode, _ := hex.DecodeString("60115f5260205ff3")
		_ = cfg.State.CreateAccount(highAddr, true)
		_ = cfg.State.SetCode(highAddr, decoyCode, tracing.CodeChangeUnspecified)
		callerCode, _ := hex.DecodeString(fmt.Sprintf(
			"60aa5f5360205f60015f5f73%x5af15060205ff3",
			highRaw[:],
		))
		callerAddr := accounts.InternAddress(common.HexToAddress("0xfc01"))
		_ = cfg.State.CreateAccount(callerAddr, true)
		_ = cfg.State.SetCode(callerAddr, callerCode, tracing.CodeChangeUnspecified)

		vmenv := NewEnv(cfg)
		rules := vmenv.ChainRules()
		cfg.State.Prepare(rules, cfg.Origin, cfg.Coinbase, callerAddr, vm.ActivePrecompiles(rules), nil)
		custom := vm.ActivePrecompiledContracts(rules)
		custom[highAddr] = highAddrPrecompile{}
		vmenv.SetPrecompiles(custom)

		rootOut, rootLeft, _, rootErr := vmenv.Call(cfg.Origin, highAddr, []byte{0xaa}, mdgas.SplitTxnGasLimit(cfg.GasLimit, 0, rules, false), cfg.Value, false)
		if rootErr != nil || len(rootOut) != 32 || rootOut[31] != 0x7e || rootOut[30] != (0xaa^0x55) {
			t.Fatalf("custom precompile root failed: err=%v out=%x", rootErr, rootOut)
		}
		nestedOut, nestedLeft, _, nestedErr := vmenv.Call(cfg.Origin, callerAddr, nil, mdgas.SplitTxnGasLimit(cfg.GasLimit, 0, rules, false), cfg.Value, false)
		if nestedErr != nil || len(nestedOut) != 32 || nestedOut[31] != 0x7e || nestedOut[30] != (0xaa^0x55) {
			t.Fatalf("custom precompile nested failed: err=%v out=%x", nestedErr, nestedOut)
		}
		t.Logf("parity custom-precompile-high rootLeft=%d nestedLeft=%d out=%x", rootLeft.Execution, nestedLeft.Execution, nestedOut[30:32])
	}
}

func BenchmarkStatefulWorkloads(b *testing.B) {
	b.Run("ERC20Transfer", func(b *testing.B) {
		cfg := newErigonOsakaCfg(b)
		raw, err := os.ReadFile(os.Getenv("TOKEN_INIT"))
		if err != nil {
			b.Skip("TOKEN_INIT not set")
		}
		initBytes, err := hex.DecodeString(strings.TrimSpace(string(raw)))
		if err != nil {
			b.Fatal(err)
		}
		_, token, _, err := Create(initBytes, cfg)
		if err != nil {
			b.Fatal(err)
		}
		ta := accounts.InternAddress(token)
		mintIn, _ := hex.DecodeString("30627b7c")
		if _, _, err := Call(ta, mintIn, cfg); err != nil {
			b.Fatal(err)
		}
		transferIn, _ := hex.DecodeString(fmt.Sprintf("a9059cbb%064x%064x", 0x5678, 1))
		out, _, err := Call(ta, transferIn, cfg)
		if err != nil || len(out) != 32 || out[31] != 1 {
			b.Fatalf("warmup: out=%x err=%v", out, err)
		}
		b.ReportAllocs()
		b.ResetTimer()
		for i := 0; i < b.N; i++ {
			out, _, err := Call(ta, transferIn, cfg)
			if err != nil || len(out) != 32 || out[31] != 1 {
				b.Fatalf("iter %d: out=%x err=%v", i, out, err)
			}
		}
	})

	b.Run("Repeated16KiB", func(b *testing.B) {
		cfg := newErigonOsakaCfg(b)
		code := make([]byte, 16384)
		prefix, _ := hex.DecodeString("602a5f5260205ff3")
		copy(code, prefix)
		addr := accounts.InternAddress(common.HexToAddress("0x2222"))
		_ = cfg.State.CreateAccount(addr, true)
		_ = cfg.State.SetCode(addr, code, tracing.CodeChangeUnspecified)
		out, _, err := Call(addr, nil, cfg)
		if err != nil || len(out) != 32 || out[31] != 42 {
			b.Fatalf("warmup: %x %v", out, err)
		}
		b.ReportAllocs()
		b.ResetTimer()
		for i := 0; i < b.N; i++ {
			out, _, err := Call(addr, nil, cfg)
			if err != nil || len(out) != 32 || out[31] != 42 {
				b.Fatalf("iter %d: %x %v", i, out, err)
			}
		}
	})

	for _, depth := range []int{2, 4, 8} {
		b.Run(fmt.Sprintf("NestedStorageD%d", depth), func(b *testing.B) {
			cfg := newErigonOsakaCfg(b)
			leafBytes, _ := hex.DecodeString("5f54600101805f555f5260205ff3")
			cur := common.HexToAddress("0x3000")
			ic := accounts.InternAddress(cur)
			_ = cfg.State.CreateAccount(ic, true)
			_ = cfg.State.SetCode(ic, leafBytes, tracing.CodeChangeUnspecified)
			for d := 1; d <= depth; d++ {
				callerHex := fmt.Sprintf("5f546001015f5560205f5f5f5f73%x5af15060205ff3", cur[:])
				cb, _ := hex.DecodeString(callerHex)
				next := common.HexToAddress(fmt.Sprintf("0x30%02x", d))
				in := accounts.InternAddress(next)
				_ = cfg.State.CreateAccount(in, true)
				_ = cfg.State.SetCode(in, cb, tracing.CodeChangeUnspecified)
				cur = next
			}
			rootAddr := accounts.InternAddress(cur)
			out, _, err := Call(rootAddr, nil, cfg)
			if err != nil || len(out) != 32 {
				b.Fatalf("warmup: %x %v", out, err)
			}
			b.ReportAllocs()
			b.ResetTimer()
			for i := 0; i < b.N; i++ {
				out, _, err := Call(rootAddr, nil, cfg)
				if err != nil || len(out) != 32 {
					b.Fatalf("iter %d: %x %v", i, out, err)
				}
			}
		})
	}

	b.Run("Nested16KiBD4", func(b *testing.B) {
		cfg := newErigonOsakaCfg(b)
		pad := func(prefix []byte) []byte {
			buf := make([]byte, 16384)
			copy(buf, prefix)
			return buf
		}
		leafBytes, _ := hex.DecodeString("5f54600101805f555f5260205ff3")
		cur := common.HexToAddress("0x4000")
		ic := accounts.InternAddress(cur)
		_ = cfg.State.CreateAccount(ic, true)
		_ = cfg.State.SetCode(ic, pad(leafBytes), tracing.CodeChangeUnspecified)
		for d := 1; d <= 4; d++ {
			callerHex := fmt.Sprintf("5f546001015f5560205f5f5f5f73%x5af15060205ff3", cur[:])
			cb, _ := hex.DecodeString(callerHex)
			next := common.HexToAddress(fmt.Sprintf("0x40%02x", d))
			in := accounts.InternAddress(next)
			_ = cfg.State.CreateAccount(in, true)
			_ = cfg.State.SetCode(in, pad(cb), tracing.CodeChangeUnspecified)
			cur = next
		}
		rootAddr := accounts.InternAddress(cur)
		out, _, err := Call(rootAddr, nil, cfg)
		if err != nil || len(out) != 32 {
			b.Fatalf("warmup: %x %v", out, err)
		}
		b.ReportAllocs()
		b.ResetTimer()
		for i := 0; i < b.N; i++ {
			out, _, err := Call(rootAddr, nil, cfg)
			if err != nil || len(out) != 32 {
				b.Fatalf("iter %d: %x %v", i, out, err)
			}
		}
	})

	b.Run("MultiInitcodeCreate", func(b *testing.B) {
		cfg := newErigonOsakaCfg(b)
		factoryHex := "716008600a5f3960085ff360005f5260205ff35f525f3560f81c6019536012600e5ff05f5260205ff3"
		fb, _ := hex.DecodeString(factoryHex)
		factory := accounts.InternAddress(common.HexToAddress("0x5000"))
		_ = cfg.State.CreateAccount(factory, true)
		_ = cfg.State.SetCode(factory, fb, tracing.CodeChangeUnspecified)
		_ = cfg.State.SetBalance(factory, *uint256.NewInt(1_000_000), tracing.BalanceChangeUnspecified)
		in := []byte{0x42}
		out, _, err := Call(factory, in, cfg)
		if err != nil || len(out) != 32 {
			b.Fatalf("warmup: %x %v", out, err)
		}
		deployed := accounts.InternAddress(common.BytesToAddress(out))
		got, _, err := Call(deployed, nil, cfg)
		if err != nil || len(got) != 32 || got[31] != 0x42 {
			b.Fatalf("deployed verify: %x %v", got, err)
		}
		b.ReportAllocs()
		b.ResetTimer()
		for i := 0; i < b.N; i++ {
			in[0] = byte(i)
			out, _, err := Call(factory, in, cfg)
			if err != nil || len(out) != 32 || common.BytesToAddress(out) == (common.Address{}) {
				b.Fatalf("iter %d: %x %v", i, out, err)
			}
		}
	})
}
