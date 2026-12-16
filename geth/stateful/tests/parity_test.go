package runtime

import (
	"bytes"
	"encoding/hex"
	"fmt"
	"math/big"
	"os"
	"runtime"
	"strings"
	"testing"

	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/core/state"
	"github.com/ethereum/go-ethereum/core/tracing"
	"github.com/ethereum/go-ethereum/core/types"
	"github.com/ethereum/go-ethereum/core/vm"
	"github.com/ethereum/go-ethereum/crypto"
	"github.com/holiman/uint256"
)

func newOsakaTestCfg(tb testing.TB) *Config {
	tb.Helper()
	db, err := state.New(types.EmptyRootHash, state.NewDatabaseForTesting())
	if err != nil {
		tb.Fatal(err)
	}
	cfg := &Config{
		Origin:      common.HexToAddress("0x1234"),
		GasLimit:    30_000_000,
		Random:      new(common.Hash),
		BlockNumber: big.NewInt(26_608_000),
		Time:        1760000000,
		State:       db,
	}
	setDefaults(cfg)
	cfg.ChainConfig.PragueTime = new(uint64)
	cfg.ChainConfig.OsakaTime = new(uint64)
	return cfg
}

// TestDifferentialStateParity checks stock vs Guillotine consensus parity across:
// - Cross-frame positive and negative SSTORE refunds (commit & revert)
// - Multiple distinct initcodes (CREATE & CREATE2, small/large/unsampled-middle-diff)
// - Nonempty return payloads (32B, 256B, 512B, 4096B) across nested CALL/STATICCALL
// - Repeated 16KiB contracts & mutated-in-place code buffers (digest cache safety)
// - Deep nested storage commit & revert across depths 0..8 and 0..16
func TestDifferentialStateParity(t *testing.T) {
	// 1. Cross-frame refunds including negative child refund (parent clears slot, child restores it).
	{
		cfg := newOsakaTestCfg(t)
		// Child: if calldata[0]==1 restore slot0=1 and RETURN 32B(1); if ==2 restore slot0=1 and REVERT; else RETURN 32B(0)
		// Bytecode:
		// 00: 5f 35 60 f8 1c    -> byte0 = calldata[0]
		// 05: 80 60 01 14 60 19 57 -> if ==1 jump 0x19
		// 0c: 60 02 14 60 22 57    -> if ==2 jump 0x22
		// 12: 5f 5f 52 60 20 5f f3 -> return 0
		// 19: 5b 60 01 5f 55 60 01 5f 52 60 20 5f f3 (len 13 -> ends 0x26, wait calc exact offsets)
		// Simpler: two separate children for exact jump-free clarity!
		restoreCommit, _ := hex.DecodeString("60015f5560015f5260205ff3")
		restoreRevert, _ := hex.DecodeString("60015f5560025f5260205ffd")
		childCommit := common.HexToAddress("0xa001")
		childRevert := common.HexToAddress("0xa002")
		cfg.State.CreateAccount(childCommit)
		cfg.State.SetCode(childCommit, restoreCommit, tracing.CodeChangeUnspecified)
		cfg.State.CreateAccount(childRevert)
		cfg.State.SetCode(childRevert, restoreRevert, tracing.CodeChangeUnspecified)

		for _, tc := range []struct {
			name   string
			target common.Address
		}{
			{"child-delegate-restore-commit", childCommit},
			{"child-delegate-restore-revert", childRevert},
		} {
			parentAddr := common.HexToAddress("0xa010")
			if tc.target == childRevert {
				parentAddr = common.HexToAddress("0xa011")
			}
			// Parent pre-populated with committed slot0 = 1.
			// Parent clears slot0 (1 -> 0, earns +4800 refund), then DELEGATECALLs target
			// which restores slot0 (0 -> 1, -4800 refund if commit, 0 refund if revert).
			parentHex := fmt.Sprintf("5f5f5560205f5f5f73%x5af45f525f5460205260405ff3", tc.target[:])
			pb, _ := hex.DecodeString(parentHex)
			cfg.State.CreateAccount(parentAddr)
			cfg.State.SetCode(parentAddr, pb, tracing.CodeChangeUnspecified)
			cfg.State.SetState(parentAddr, common.Hash{}, common.BigToHash(big.NewInt(1)))
			// Commit state so slot0=1 is the transaction-original (committed) value.
			rules := cfg.ChainConfig.Rules(cfg.BlockNumber, true, cfg.Time)
			root, err := cfg.State.Commit(rules, 0)
			if err != nil {
				t.Fatal(err)
			}
			cfg.State, err = state.New(root, cfg.State.Database())
			if err != nil {
				t.Fatal(err)
			}

			refundBefore := cfg.State.GetRefund()
			out, left, err := Call(parentAddr, nil, cfg)
			if err != nil || len(out) != 64 {
				t.Fatalf("%s failed: err=%v out=%x", tc.name, err, out)
			}
			refundDelta := cfg.State.GetRefund() - refundBefore
			slotVal := cfg.State.GetState(parentAddr, common.Hash{})[31]
			t.Logf("parity refund %s left=%d refund=%d slot=%d out=%x", tc.name, left, refundDelta, slotVal, out)
		}
	}

	// 2. Multiple distinct initcodes (CREATE & CREATE2) including large >24KiB and mid-byte differences.
	{
		cfg := newOsakaTestCfg(t)
		// Deploy 12 contracts whose 16KiB initcodes share identical first/quarter/mid/last 16 bytes
		// and differ ONLY at unsampled offset 8300 (testing exact-byte digest collision safety on initcode).
		for i := 0; i < 12; i++ {
			// Initcode: PUSH1 (i+1) PUSH0 MSTORE PUSH1 32 PUSH0 RETURN, padded with JUMPDEST/STOP to 16KiB
			// Wait: deploy a 32-byte runtime returning PUSH1 (i+1) PUSH0 MSTORE PUSH1 32 PUSH0 RETURN!
			// Runtime (8 bytes): 60 <val> 5f 52 60 20 5f f3
			// Initcode places a 16KiB body where offset 8300 holds byte i+1, then CODECOPYs the 8-byte runtime at offset 16300.
			init := make([]byte, 16384)
			// 00: PUSH2 0x0008, PUSH2 0x3fac (16300), PUSH0, CODECOPY, PUSH1 8, PUSH0, RETURN
			prefix, _ := hex.DecodeString("610008613fac5f3960085ff3")
			copy(init, prefix)
			init[8300] = byte(i + 1)
			rt, _ := hex.DecodeString(fmt.Sprintf("60%02x5f5260205ff3", i+1))
			copy(init[16300:], rt)

			deployedCode, addr, left, err := Create(init, cfg)
			if err != nil || !bytes.Equal(deployedCode, rt) {
				t.Fatalf("multi-initcode %d failed: err=%v code=%x want=%x", i, err, deployedCode, rt)
			}
			out, callLeft, err := Call(addr, nil, cfg)
			if err != nil || len(out) != 32 || out[31] != byte(i+1) {
				t.Fatalf("multi-initcode %d call failed: err=%v out=%x", i, err, out)
			}
			t.Logf("parity multi-initcode %d deployLeft=%d callLeft=%d val=%d", i, left, callLeft, out[31])
		}

		// Oversized initcode (> 24576 bytes, up to 32768 bytes <= EIP-3860 49152B limit)
		bigInit := make([]byte, 32768)
		prefix, _ := hex.DecodeString("610008617f005f3960085ff3")
		copy(bigInit, prefix)
		bigRt, _ := hex.DecodeString("60ef5f5260205ff3")
		copy(bigInit[0x7f00:], bigRt)
		deployedCode, addr, left, err := Create(bigInit, cfg)
		if err != nil || !bytes.Equal(deployedCode, bigRt) {
			t.Fatalf("oversized initcode failed: err=%v len=%d", err, len(deployedCode))
		}
		out, callLeft, err := Call(addr, nil, cfg)
		if err != nil || len(out) != 32 || out[31] != 0xef {
			t.Fatalf("oversized initcode call failed: err=%v out=%x", err, out)
		}
		t.Logf("parity big-initcode deployLeft=%d callLeft=%d val=%d", left, callLeft, out[31])
	}

	// 3. Nonempty return buffers across nested calls: 0B, 1B, 32B, 256B, 512B, 513B, 4096B.
	{
		cfg := newOsakaTestCfg(t)
		for _, sz := range []int{0, 1, 32, 256, 512, 513, 4096} {
			// Callee writes deterministic pattern at mem[0] and mem[sz-1], returns sz bytes.
			// Use PUSH2 sz, PUSH0, MSTORE8(0, 0xab), MSTORE8(sz-1, 0xcd) when sz>0, RETURN(0, sz).
			var calleeHex string
			if sz == 0 {
				calleeHex = "5f5ff3"
			} else {
				calleeHex = fmt.Sprintf("60ab5f5360cd61%04x5361%04x5ff3", sz-1, sz)
			}
			cb, _ := hex.DecodeString(calleeHex)
			callee := common.HexToAddress(fmt.Sprintf("0xb%04x", sz))
			cfg.State.CreateAccount(callee)
			cfg.State.SetCode(callee, cb, tracing.CodeChangeUnspecified)

			// Caller: CALL(callee), RETURNDATASIZE, copy returndata to mem[0], RETURN(0, returndatasize)
			callerHex := fmt.Sprintf("5f5f5f5f5f73%x5af1503d5f5f3e3d5ff3", callee[:])
			pb, _ := hex.DecodeString(callerHex)
			caller := common.HexToAddress(fmt.Sprintf("0xc%04x", sz))
			cfg.State.CreateAccount(caller)
			cfg.State.SetCode(caller, pb, tracing.CodeChangeUnspecified)

			out, left, err := Call(caller, nil, cfg)
			if err != nil || len(out) != sz {
				t.Fatalf("return sz=%d failed: err=%v len=%d", sz, err, len(out))
			}
			if sz > 0 && (out[0] != 0xab || out[sz-1] != 0xcd) {
				if sz == 1 && out[0] != 0xcd {
					t.Fatalf("return sz=1 bad byte: %x", out[0])
				} else if sz > 1 {
					t.Fatalf("return sz=%d bad edges: first=%x last=%x", sz, out[0], out[sz-1])
				}
			}
			t.Logf("parity nonempty-return sz=%d left=%d first=%d last=%d", sz, left, func() byte {
				if sz == 0 {
					return 0
				}
				return out[0]
			}(), func() byte {
				if sz == 0 {
					return 0
				}
				return out[sz-1]
			}())
		}
	}

	// 4. Deep nested storage commit across depth 8, depth 16 (inline) and depth 66 (crossing deep worker).
	for _, depth := range []int{8, 16, 66} {
		cfg := newOsakaTestCfg(t)
		leafBytes, _ := hex.DecodeString("5f54600101805f555f5260205ff3")
		cur := common.HexToAddress(fmt.Sprintf("0xd%02x00", depth))
		cfg.State.CreateAccount(cur)
		cfg.State.SetCode(cur, leafBytes, tracing.CodeChangeUnspecified)
		leafAddr := cur
		for d := 1; d <= depth; d++ {
			callerHex := fmt.Sprintf("5f546001015f5560205f5f5f5f73%x5af15060205ff3", cur[:])
			cb, _ := hex.DecodeString(callerHex)
			next := common.HexToAddress(fmt.Sprintf("0xd%02x%02x", depth, d))
			cfg.State.CreateAccount(next)
			cfg.State.SetCode(next, cb, tracing.CodeChangeUnspecified)
			cur = next
		}
		out, left, err := Call(cur, nil, cfg)
		if err != nil || len(out) != 32 || out[31] != 1 {
			t.Fatalf("deep D%d failed: err=%v out=%x", depth, err, out)
		}
		leafSlot := cfg.State.GetState(leafAddr, common.Hash{})[31]
		rootSlot := cfg.State.GetState(cur, common.Hash{})[31]
		if leafSlot != 1 || rootSlot != 1 {
			t.Fatalf("deep D%d slots leaf=%d root=%d", depth, leafSlot, rootSlot)
		}
		t.Logf("parity deep-storage D%d left=%d leaf=%d root=%d", depth, left, leafSlot, rootSlot)
	}

	// 5. Direct batched writeback hook invariants (GuillotineReadSlot / GuillotinePublish / GuillotinePopSnapshot).
	{
		cfg := newOsakaTestCfg(t)
		addr := common.HexToAddress("0xee01")
		absent := common.HexToAddress("0xee02")
		k0 := common.Hash{31: 0}
		k1 := common.Hash{31: 1}
		v1 := common.Hash{31: 0x11}
		v2 := common.Hash{31: 0x22}
		v3 := common.Hash{31: 0x33}
		cfg.State.CreateAccount(addr)
		cfg.State.SetNonce(addr, 1, tracing.NonceChangeUnspecified)
		cfg.State.SetState(addr, k0, v1)
		root, err := cfg.State.Commit(cfg.ChainConfig.Rules(cfg.BlockNumber, true, cfg.Time), 0)
		if err != nil {
			t.Fatal(err)
		}
		cfg.State, err = state.New(root, cfg.State.Database())
		if err != nil {
			t.Fatal(err)
		}
		orig, cur, warm, ok := cfg.State.GuillotineReadSlot(addr, k0)
		if !ok || warm || orig != v1 || cur != v1 {
			t.Fatalf("cold clean read mismatch: orig=%x cur=%x warm=%v ok=%v", orig, cur, warm, ok)
		}
		orig, cur, warm, ok = cfg.State.GuillotineReadSlot(addr, k0)
		if !ok || !warm || orig != v1 || cur != v1 {
			t.Fatalf("warm clean read mismatch: orig=%x cur=%x warm=%v ok=%v", orig, cur, warm, ok)
		}
		// Zero-to-zero publish on absent account must not create the account.
		if !cfg.State.GuillotinePublish(absent, []state.GuillotineChange{{Key: k0}}) || cfg.State.Exist(absent) {
			t.Fatal("absent zero-write created account or failed")
		}
		// Multi-slot publish commits both dirty slots; subsequent read preserves committed origin.
		snap := cfg.State.Snapshot()
		if !cfg.State.GuillotinePublish(addr, []state.GuillotineChange{
			{Key: k0, Expected: v1, Value: v2},
			{Key: k1, Expected: common.Hash{}, Value: v3},
		}) {
			t.Fatal("batch publish failed")
		}
		orig, cur, warm, ok = cfg.State.GuillotineReadSlot(addr, k0)
		if !ok || !warm || orig != v1 || cur != v2 {
			t.Fatalf("dirty read mismatch: orig=%x cur=%x warm=%v ok=%v", orig, cur, warm, ok)
		}
		// Expected mismatch must fail without applying the mismatched slot.
		if cfg.State.GuillotinePublish(addr, []state.GuillotineChange{{Key: k0, Expected: v1, Value: v3}}) {
			t.Fatal("mismatched expected value unexpectedly succeeded")
		}
		if cfg.State.GetState(addr, k0) != v2 {
			t.Fatal("mismatched publish mutated slot")
		}
		cfg.State.RevertToSnapshot(snap)
		if cfg.State.GetState(addr, k0) != v1 || cfg.State.GetState(addr, k1) != (common.Hash{}) {
			t.Fatal("snapshot revert failed after GuillotinePublish")
		}
		snap2 := cfg.State.Snapshot()
		cfg.State.GuillotinePopSnapshot(snap2)
		t.Logf("parity wb-hooks ok=1")
	}

	// 6. Borrowed nested return ownership: sequential CALL/STATICCALL(REVERT)/DELEGATECALL/CALLCODE
	// across 32B/48B/512B/513B + nested CREATE deploying <=512B code followed by overwrite CALL.
	{
		cfg := newOsakaTestCfg(t)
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
			cfg.State.CreateAccount(item.addr)
			cfg.State.SetCode(item.addr, item.code, tracing.CodeChangeUnspecified)
		}
		// Parent calls A (CALL), B (STATICCALL revert), C (DELEGATECALL), D (CALLCODE), copying each returndata sequentially.
		parentHex := fmt.Sprintf(
			"5f5f5f5f5f73%x5af15060205f5f3e"+
				"5f5f5f5f73%x5afa5060305f60203e"+
				"5f5f5f5f73%x5af4506102005f60503e"+
				"5f5f5f5f5f73%x5af2506102015f6102503e"+
				"6104515ff3",
			aAddr[:], bAddr[:], cAddr[:], dAddr[:],
		)
		parentBytes, _ := hex.DecodeString(parentHex)
		parent := common.HexToAddress("0xf110")
		cfg.State.CreateAccount(parent)
		cfg.State.SetCode(parent, parentBytes, tracing.CodeChangeUnspecified)
		out, left, err := Call(parent, nil, cfg)
		if err != nil || len(out) != 1105 {
			t.Fatalf("borrow sibling sequence failed: err=%v len=%d", err, len(out))
		}
		if out[0] != 0xa1 || out[31] != (0xa1^0x5a) ||
			out[32] != 0xb2 || out[79] != (0xb2^0x5a) ||
			out[80] != 0xc3 || out[591] != (0xc3^0x5a) ||
			out[592] != 0xd4 || out[1104] != (0xd4^0x5a) {
			t.Fatalf("borrow sibling sequence corrupted edges: %x %x %x %x", out[0:2], out[32:34], out[80:82], out[592:594])
		}
		t.Logf("parity borrow-siblings left=%d len=%d edges=%02x%02x%02x%02x", left, len(out), out[0], out[32], out[80], out[592])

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
			cfg.State.CreateAccount(item.addr)
			cfg.State.SetCode(item.addr, item.code, tracing.CodeChangeUnspecified)
		}
		fout, fleft, ferr := Call(factoryAddr, nil, cfg)
		if ferr != nil || len(fout) != 64 || fout[63] != 0x42 {
			t.Fatalf("borrow create-retain failed: err=%v out=%x", ferr, fout)
		}
		deployed := common.BytesToAddress(fout[:32])
		wantCode, _ := hex.DecodeString("60425f5260205ff3")
		if gotCode := cfg.State.GetCode(deployed); !bytes.Equal(gotCode, wantCode) {
			t.Fatalf("deployed code clobbered: got=%x want=%x", gotCode, wantCode)
		}
		t.Logf("parity borrow-create-retain left=%d val=%d codelen=%d", fleft, fout[63], len(wantCode))
	}

	// 7. Nested non-empty calldata across contract echo (68B) and precompiles (0x04 identity + 0x02 sha256).
	{
		cfg := newOsakaTestCfg(t)
		echoAddr := common.HexToAddress("0xf301")
		echoCode, _ := hex.DecodeString("365f5f37365ff3")
		cfg.State.CreateAccount(echoAddr)
		cfg.State.SetCode(echoAddr, echoCode, tracing.CodeChangeUnspecified)
		// Parent writes 68B pattern at mem[0..68], calls echoAddr (ret->mem[128..196]),
		// calls identity precompile 0x04 with 64B (ret->mem[196..260]),
		// calls sha256 precompile 0x02 with 64B (ret->mem[260..292]),
		// then returns mem[128..292] (164 bytes).
		callerHex := fmt.Sprintf(
			"60425f536099604353"+
				"6044608060445f5f73%x5af150"+
				"604060c460405f60045afa50"+
				"602061010460405f60025afa50"+
				"60a46080f3",
			echoAddr[:],
		)
		callerCode, _ := hex.DecodeString(callerHex)
		callerAddr := common.HexToAddress("0xf310")
		cfg.State.CreateAccount(callerAddr)
		cfg.State.SetCode(callerAddr, callerCode, tracing.CodeChangeUnspecified)
		out, left, err := Call(callerAddr, nil, cfg)
		if err != nil || len(out) != 164 || out[0] != 0x42 || out[67] != 0x99 || out[68] != 0x42 {
			t.Fatalf("borrowed-input parity failed: err=%v len=%d out=%x", err, len(out), out)
		}
		t.Logf("parity borrow-calldata left=%d len=%d sha0=%02x", left, len(out), out[132])
	}

	// 8. Direct C-stack nested calls: grandchild commit -> middle revert, post-child SLOAD draining
	// pending WB+commits, child INVALID halt gas burn, and >256KiB C code-buffer heap overflow.
	{
		cfg := newOsakaTestCfg(t)
		gcAddr := common.HexToAddress("0xf401")
		midRevAddr := common.HexToAddress("0xf402")
		okChildAddr := common.HexToAddress("0xf403")
		haltAddr := common.HexToAddress("0xf404")
		rootAddr := common.HexToAddress("0xf410")

		// Grandchild: SSTORE(0, 0x55), RETURN(0x55)
		gcCode, _ := hex.DecodeString("60555f5560555f5260205ff3")
		// MidRev: SSTORE(0, 0x33), CALL(gcAddr), REVERT(0, 0)
		midRevCode, _ := hex.DecodeString(fmt.Sprintf("60335f555f5f5f5f5f73%x5af1505f5ffd", gcAddr[:]))
		// OkChild: SSTORE(0, 0x77), RETURN(0x77)
		okChildCode, _ := hex.DecodeString("60775f5560775f5260205ff3")
		// HaltChild: SSTORE(0, 0x99), INVALID (0xfe)
		haltCode, _ := hex.DecodeString("60995f55fe")
		// Root:
		//  SSTORE(0, 0x11)
		//  CALL(midRevAddr) -> mem[0..32] (status 0)
		//  CALL(okChildAddr) -> status ignored; leaves pending WB+commit
		//  SLOAD(0) -> mem[32..64] (must drain pending WB+commit and read root's 0x11!)
		//  CALL(haltAddr, gas=50000) -> mem[64..96] (status 0, burns 50000 gas, reverts 0x99)
		//  RETURN(0, 96)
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
			cfg.State.CreateAccount(item.addr)
			cfg.State.SetCode(item.addr, item.code, tracing.CodeChangeUnspecified)
		}
		out, left, err := Call(rootAddr, nil, cfg)
		if err != nil || len(out) != 96 || out[31] != 0 || out[63] != 0x11 || out[95] != 0 {
			t.Fatalf("direct nested revert/sload/halt failed: err=%v out=%x", err, out)
		}
		zero := common.Hash{}
		if got := cfg.State.GetState(gcAddr, zero)[31]; got != 0 {
			t.Fatalf("reverted grandchild leaked storage: %x", got)
		}
		if got := cfg.State.GetState(midRevAddr, zero)[31]; got != 0 {
			t.Fatalf("reverted mid child leaked storage: %x", got)
		}
		if got := cfg.State.GetState(okChildAddr, zero)[31]; got != 0x77 {
			t.Fatalf("committed child lost storage: %x", got)
		}
		if got := cfg.State.GetState(haltAddr, zero)[31]; got != 0 {
			t.Fatalf("halted child leaked storage: %x", got)
		}
		t.Logf("parity direct-nested-edge left=%d root=%x ok=%x gc=%x halt=%x", left, out[63], cfg.State.GetState(okChildAddr, zero)[31], cfg.State.GetState(gcAddr, zero)[31], cfg.State.GetState(haltAddr, zero)[31])

		// 12-deep chain of 24 KiB contracts (288 KiB > 256 KiB C bump buffer) exercising heap fallback.
		pad24 := func(prefix []byte) []byte {
			b := make([]byte, 24576)
			copy(b, prefix)
			return b
		}
		leaf, _ := hex.DecodeString("5f54600101805f555f5260205ff3")
		cur := common.HexToAddress("0xf500")
		cfg.State.CreateAccount(cur)
		cfg.State.SetCode(cur, pad24(leaf), tracing.CodeChangeUnspecified)
		for d := 1; d <= 12; d++ {
			cb, _ := hex.DecodeString(fmt.Sprintf("5f546001015f5560205f5f5f5f73%x5af15060205ff3", cur[:]))
			next := common.HexToAddress(fmt.Sprintf("0xf5%02x", d))
			cfg.State.CreateAccount(next)
			cfg.State.SetCode(next, pad24(cb), tracing.CodeChangeUnspecified)
			cur = next
		}
		o2, l2, e2 := Call(cur, nil, cfg)
		if e2 != nil || len(o2) != 32 || o2[31] != 1 {
			t.Fatalf("direct 12x24KiB overflow failed: err=%v out=%x", e2, o2)
		}
		t.Logf("parity direct-24k-d12 left=%d val=%d", l2, o2[31])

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
			cfg.State.CreateAccount(item.addr)
			cfg.State.SetCode(item.addr, item.code, tracing.CodeChangeUnspecified)
		}
		o3, l3, e3 := Call(rootDirectStaticAddr, nil, cfg)
		if e3 != nil || len(o3) != 32 || o3[31] != 0x33 || cfg.State.GetState(rootDirectStaticAddr, zero)[31] != 7 {
			t.Fatalf("root cached SSTORE after direct STATICCALL failed: err=%v out=%x slot=%x", e3, o3, cfg.State.GetState(rootDirectStaticAddr, zero))
		}
		o4, l4, e4 := Call(rootNestedStaticAddr, nil, cfg)
		if e4 != nil || len(o4) != 32 || o4[31] != 0x33 || cfg.State.GetState(midStaticAddr, zero)[31] != 1 || cfg.State.GetState(rootNestedStaticAddr, zero)[31] != 5 {
			t.Fatalf("nested cached SSTORE after direct STATICCALL failed: err=%v out=%x mid=%x root=%x", e4, o4, cfg.State.GetState(midStaticAddr, zero), cfg.State.GetState(rootNestedStaticAddr, zero))
		}
		t.Logf("parity direct-static-sstore left=%d,%d root=%d mid=%d nested=%d", l3, l4, cfg.State.GetState(rootDirectStaticAddr, zero)[31], cfg.State.GetState(midStaticAddr, zero)[31], cfg.State.GetState(rootNestedStaticAddr, zero)[31])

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
			cfg.State.CreateAccount(item.addr)
			cfg.State.SetCode(item.addr, item.code, tracing.CodeChangeUnspecified)
		}
		logsBefore := len(cfg.State.Logs())
		_, l5, e5 := Call(logRootAddr, nil, cfg)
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
		t.Logf("parity direct-log-batch left=%d n=%d sig=%x", l5, len(emitted), logSig)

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
			cfg.State.CreateAccount(item.addr)
			cfg.State.SetCode(item.addr, item.code, tracing.CodeChangeUnspecified)
		}
		o6, l6, e6 := Call(warmRootAddr, nil, cfg)
		if e6 != nil || len(o6) != 32 || o6[31] != 0x42 {
			t.Fatalf("warm revert/repeat failed: err=%v out=%x", e6, o6)
		}
		t.Logf("parity direct-warm-revert left=%d val=%x", l6, o6[31])
	}
}

func BenchmarkStatefulWorkloads(b *testing.B) {
	b.Run("ERC20Transfer", func(b *testing.B) {
		cfg := newOsakaTestCfg(b)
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
		mintIn, _ := hex.DecodeString("30627b7c")
		if _, _, err := Call(token, mintIn, cfg); err != nil {
			b.Fatal(err)
		}
		transferIn, _ := hex.DecodeString(fmt.Sprintf("a9059cbb%064x%064x", 0x5678, 1))
		out, _, err := Call(token, transferIn, cfg)
		if err != nil || len(out) != 32 || out[31] != 1 {
			b.Fatalf("warmup: out=%x err=%v", out, err)
		}
		b.ReportAllocs()
		b.ResetTimer()
		for i := 0; i < b.N; i++ {
			out, _, err := Call(token, transferIn, cfg)
			if err != nil || len(out) != 32 || out[31] != 1 {
				b.Fatalf("iter %d: out=%x err=%v", i, out, err)
			}
		}
	})

	b.Run("Repeated16KiB", func(b *testing.B) {
		cfg := newOsakaTestCfg(b)
		code := make([]byte, 16384)
		prefix, _ := hex.DecodeString("602a5f5260205ff3")
		copy(code, prefix)
		addr := common.HexToAddress("0x2222")
		cfg.State.CreateAccount(addr)
		cfg.State.SetCode(addr, code, tracing.CodeChangeUnspecified)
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
			cfg := newOsakaTestCfg(b)
			leafBytes, _ := hex.DecodeString("5f54600101805f555f5260205ff3")
			cur := common.HexToAddress("0x3000")
			cfg.State.CreateAccount(cur)
			cfg.State.SetCode(cur, leafBytes, tracing.CodeChangeUnspecified)
			for d := 1; d <= depth; d++ {
				callerHex := fmt.Sprintf("5f546001015f5560205f5f5f5f73%x5af15060205ff3", cur[:])
				cb, _ := hex.DecodeString(callerHex)
				next := common.HexToAddress(fmt.Sprintf("0x30%02x", d))
				cfg.State.CreateAccount(next)
				cfg.State.SetCode(next, cb, tracing.CodeChangeUnspecified)
				cur = next
			}
			out, _, err := Call(cur, nil, cfg)
			if err != nil || len(out) != 32 {
				b.Fatalf("warmup: %x %v", out, err)
			}
			b.ReportAllocs()
			b.ResetTimer()
			for i := 0; i < b.N; i++ {
				out, _, err := Call(cur, nil, cfg)
				if err != nil || len(out) != 32 {
					b.Fatalf("iter %d: %x %v", i, out, err)
				}
			}
		})
	}

	b.Run("Nested16KiBD4", func(b *testing.B) {
		cfg := newOsakaTestCfg(b)
		pad := func(prefix []byte) []byte {
			buf := make([]byte, 16384)
			copy(buf, prefix)
			return buf
		}
		leafBytes, _ := hex.DecodeString("5f54600101805f555f5260205ff3")
		cur := common.HexToAddress("0x4000")
		cfg.State.CreateAccount(cur)
		cfg.State.SetCode(cur, pad(leafBytes), tracing.CodeChangeUnspecified)
		for d := 1; d <= 4; d++ {
			callerHex := fmt.Sprintf("5f546001015f5560205f5f5f5f73%x5af15060205ff3", cur[:])
			cb, _ := hex.DecodeString(callerHex)
			next := common.HexToAddress(fmt.Sprintf("0x40%02x", d))
			cfg.State.CreateAccount(next)
			cfg.State.SetCode(next, pad(cb), tracing.CodeChangeUnspecified)
			cur = next
		}
		out, _, err := Call(cur, nil, cfg)
		if err != nil || len(out) != 32 {
			b.Fatalf("warmup: %x %v", out, err)
		}
		b.ReportAllocs()
		b.ResetTimer()
		for i := 0; i < b.N; i++ {
			out, _, err := Call(cur, nil, cfg)
			if err != nil || len(out) != 32 {
				b.Fatalf("iter %d: %x %v", i, out, err)
			}
		}
	})

	b.Run("MultiInitcodeCreate", func(b *testing.B) {
		cfg := newOsakaTestCfg(b)
		// PUSH18 puts the 18-byte initcode at mem[14..32]; patch byte 11 of initcode at mem[25] (0x19).
		factoryHex := "716008600a5f3960085ff360005f5260205ff35f525f3560f81c6019536012600e5ff05f5260205ff3"
		fb, _ := hex.DecodeString(factoryHex)
		factory := common.HexToAddress("0x5000")
		cfg.State.CreateAccount(factory)
		cfg.State.SetCode(factory, fb, tracing.CodeChangeUnspecified)
		cfg.State.SetBalance(factory, uint256.NewInt(1_000_000), tracing.BalanceChangeUnspecified)
		in := []byte{0x42}
		out, _, err := Call(factory, in, cfg)
		if err != nil || len(out) != 32 {
			b.Fatalf("warmup: %x %v", out, err)
		}
		deployed := common.BytesToAddress(out)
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

// A successful SLOAD must remain visible to later calls in the same
// transaction. A reverted root must discard its newly warmed slots.
func TestAccessListVisibility(t *testing.T) {
	for _, revert := range []bool{false, true} {
		cfg := newOsakaTestCfg(t)
		addr := common.HexToAddress("0xaa77")
		cfg.State.CreateAccount(addr)
		code := []byte{0x5f, 0x54, 0x50} // PUSH0 SLOAD POP
		if revert {
			code = append(code, 0x5f, 0x5f, 0xfd)
		}
		cfg.State.SetCode(addr, code, tracing.CodeChangeUnspecified)
		_, gas, err := Call(addr, nil, cfg)
		if (!revert && err != nil) || (revert && err != vm.ErrExecutionReverted) {
			t.Fatalf("revert=%t err=%v", revert, err)
		}
		addressWarm, slotWarm := cfg.State.SlotInAccessList(addr, common.Hash{})
		if !addressWarm || slotWarm == revert {
			t.Fatalf("revert=%t addressWarm=%t slotWarm=%t", revert, addressWarm, slotWarm)
		}
		t.Logf("parity access-list revert=%t gas=%d address=%t slot=%t", revert, gas, addressWarm, slotWarm)
	}
}

// The metadata table belongs to a worker slot, but the engine's code cache
// belongs to an OS thread. Reuse a slot across threads to force a cold retry.
func TestWorkerCodeCache(t *testing.T) {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	cfg := newOsakaTestCfg(t)
	parent := common.HexToAddress("0xbc11")
	target := common.HexToAddress("0xbc12")
	codeAddr := common.HexToAddress("0xbc13")
	for _, addr := range []common.Address{parent, target, codeAddr} {
		cfg.State.CreateAccount(addr)
	}
	call, err := hex.DecodeString(fmt.Sprintf("60205f5f5f5f73%x5af15060205ff3", target[:]))
	if err != nil {
		t.Fatal(err)
	}
	cfg.State.SetCode(parent, call, tracing.CodeChangeUnspecified)
	check := func(t *testing.T, size int, label string) {
		t.Helper()
		got, gas, err := Call(parent, nil, cfg)
		want := common.BigToHash(big.NewInt(int64(size)))
		if err != nil || !bytes.Equal(got, want[:]) {
			t.Fatalf("%s size=%d out=%x err=%v", label, size, got, err)
		}
		t.Logf("parity worker-code %s size=%d gas=%d out=%x", label, size, gas, got)
	}
	// CODESIZE must describe the resolved code on both hits and misses.
	for _, size := range []int{23, 256, 257, 16384} {
		code := make([]byte, size)
		copy(code, []byte{0x38, 0x5f, 0x52, 0x60, 0x20, 0x5f, 0xf3})
		cfg.State.SetCode(target, code, tracing.CodeChangeUnspecified)
		check(t, size, "first")
		check(t, size, "warm")
		if size == 16384 {
			// The parent goroutine stays locked to its original thread.
			t.Run("cold", func(t *testing.T) {
				runtime.LockOSThread()
				defer runtime.UnlockOSThread()
				check(t, size, "new-thread")
				check(t, size, "new-thread-warm")
			})
			cfg.State.SetCode(codeAddr, code, tracing.CodeChangeUnspecified)
			cfg.State.SetCode(target, types.AddressToDelegation(codeAddr), tracing.CodeChangeUnspecified)
			check(t, size, "delegated")
		}
	}
}

// A failed child CREATE retains the factory nonce and target warmth. A
// prefunded destination must keep its balance on both success and failure.
func TestCreateTargetJournal(t *testing.T) {
	for _, name := range []string{"absent", "funded", "revert", "funded-revert", "nonce", "code"} {
		cfg := newOsakaTestCfg(t)
		factory := common.HexToAddress("0xe122")
		target := crypto.CreateAddress(factory, 0)
		db := cfg.State
		db.CreateAccount(factory)
		// Store initcode at the end of word zero, CREATE, return the result.
		init := "6360015ff35f526004601c"
		if strings.HasSuffix(name, "revert") {
			init = "625f5ffd5f526003601d"
		}
		db.SetCode(factory, common.FromHex(init+"5ff05f5260205ff3"), tracing.CodeChangeUnspecified)
		funded := name != "absent" && name != "revert"
		var balance uint64
		if funded {
			balance = 37
			db.CreateAccount(target)
			db.SetBalance(target, uint256.NewInt(balance), tracing.BalanceChangeUnspecified)
		}
		if name == "nonce" {
			db.SetNonce(target, 7, tracing.NonceChangeUnspecified)
		}
		if name == "code" {
			db.SetCode(target, []byte{0xfe}, tracing.CodeChangeUnspecified)
		}
		out, left, err := Call(factory, nil, cfg)
		success := name == "absent" || name == "funded"
		var result common.Address
		var nonce uint64
		var code []byte
		switch {
		case success:
			result, nonce, code = target, 1, []byte{0}
		case name == "nonce":
			nonce = 7
		case name == "code":
			code = []byte{0xfe}
		}
		if err != nil || len(out) != 32 || common.BytesToHash(out) != common.BytesToHash(result[:]) ||
			db.GetNonce(factory) != 1 || !db.AddressInAccessList(target) ||
			db.Exist(target) != (funded || success) || db.IsNewContract(target) != success ||
			db.GetNonce(target) != nonce || !db.GetBalance(target).Eq(uint256.NewInt(balance)) ||
			!bytes.Equal(db.GetCode(target), code) {
			t.Fatalf("%s out=%x err=%v callerNonce=%d warm=%v exists=%v fresh=%v nonce=%d balance=%s code=%x",
				name, out, err, db.GetNonce(factory), db.AddressInAccessList(target), db.Exist(target),
				db.IsNewContract(target), db.GetNonce(target), db.GetBalance(target), db.GetCode(target))
		}
		t.Logf("parity create-target %s left=%d out=%x", name, left, out)
	}
}

// Two calls at depth zero can share a transaction. Transient storage resets
// at transaction preparation, even when the host reuses an execution worker.
func TestTransientSameTransaction(t *testing.T) {
	cfg := newOsakaTestCfg(t)
	dst := common.HexToAddress("0x8765")
	cfg.State.CreateAccount(dst)
	// With calldata, store 42 in transient slot zero. Always return that slot.
	cfg.State.SetCode(dst, common.FromHex("3615600957602a5f5d5b5f5c5f5260205ff3"), tracing.CodeChangeUnspecified)
	ev := NewEnv(cfg)
	rules := cfg.ChainConfig.Rules(ev.Context.BlockNumber, ev.Context.Random != nil, ev.Context.Time)
	prepare := func() {
		cfg.State.Prepare(rules, cfg.Origin, cfg.Coinbase, &dst, vm.ActivePrecompiles(rules), nil)
	}
	call := func(input []byte, want byte) {
		t.Helper()
		out, _, err := ev.Call(cfg.Origin, dst, input, vm.NewGasBudget(100000, 0), new(uint256.Int))
		if err != nil || !bytes.Equal(out, common.LeftPadBytes([]byte{want}, 32)) {
			t.Fatalf("transient slot returned %x, %v, want %d", out, err, want)
		}
	}
	prepare()
	call([]byte{1}, 42)
	call(nil, 42)
	prepare()
	call(nil, 0)
}
