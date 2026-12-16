package runtime

import (
	"encoding/binary"
	"encoding/hex"
	"fmt"
	"testing"

	"github.com/erigontech/erigon/common"
	"github.com/erigontech/erigon/common/crypto"
	"github.com/erigontech/erigon/execution/tracing"
	"github.com/erigontech/erigon/execution/types/accounts"
	"github.com/holiman/uint256"
)

// TestLargeCodeHashedParity validates semantic parity (stock vs Guillotine)
// for content-addressed large-bytecode execution, cold-miss retry, 5-way
// same-hash-bucket reentrancy (pin overflow), CALL/DELEGATECALL/STATICCALL/
// CALLCODE, reverts, CODECOPY/CODESIZE, and EIP-7702 delegation to large code.
func TestLargeCodeHashedParity(t *testing.T) {
	// 1. 5-way colliding Keccak-256 hash-bucket reentrancy (all 5 contracts
	// map to digest cache set 11, forcing 4 pinned ways + 5th uncached way).
	t.Run("5WayCollidingReentrancy", func(t *testing.T) {
		cfg := newErigonOsakaCfg(t)
		const codeLen = 4096
		const targetSet = 11

		var addrs [5]common.Address
		var codes [5][]byte
		var expectTail [5]byte

		// Build from leaf (0) to root (4). Each contract:
		// - SLOAD(0), ADD 1, SSTORE(0)
		// - CODECOPY(dest=0, off=codeLen-32, len=32), MLOAD(0) -> tailWord
		// - If d > 0: CALL(addrs[d-1], retOff=32, retSize=32), MLOAD(32), ADD
		// - MSTORE(0), RETURN(0, 32)
		for d := 0; d < 5; d++ {
			addrs[d] = common.HexToAddress(fmt.Sprintf("0x91%02x", d+1))
			var prefix []byte
			if d == 0 {
				prefix, _ = hex.DecodeString(
					"5f546001015f55" + // SLOAD(0)+1 -> SSTORE(0)
						"6020610fe05f39" + // CODECOPY(0, 4064, 32)
						"60205ff3", // RETURN(0, 32)
				)
			} else {
				prefix, _ = hex.DecodeString(fmt.Sprintf(
					"5f546001015f55"+ // SLOAD(0)+1 -> SSTORE(0)
						"6020610fe05f39"+ // CODECOPY(0, 4064, 32)
						"5f51"+ // MLOAD(0) -> myTail
						"602060205f5f5f73%x5af150"+ // CALL(addrs[d-1], ret=[32..64])
						"60205101"+ // MLOAD(32) + myTail
						"5f5260205ff3", // MSTORE(0), RETURN(0, 32)
					addrs[d-1][:],
				))
			}
			// Search nonce in bytes [codeLen-40..codeLen-32] so keccak256(code)[0]&63 == targetSet.
			// Tail word [codeLen-32..codeLen] holds unique marker (d+1)*0x11 in last byte.
			buf := make([]byte, codeLen)
			for i := range buf {
				buf[i] = 0x5b
			}
			copy(buf, prefix)
			expectTail[d] = byte((d + 1) * 0x11)
			buf[codeLen-1] = expectTail[d]
			for nonce := uint64(1); ; nonce++ {
				binary.LittleEndian.PutUint64(buf[codeLen-40:codeLen-32], nonce)
				h := crypto.Keccak256Hash(buf)
				if h[0]&63 == targetSet {
					codes[d] = buf
					break
				}
			}
			ia := accounts.InternAddress(addrs[d])
			_ = cfg.State.CreateAccount(ia, true)
			_ = cfg.State.SetCode(ia, codes[d], tracing.CodeChangeUnspecified)
		}

		// Run twice: first exercises cold miss + retry + 5-way pin overflow; second exercises warm hits.
		wantSum := byte(0x11 + 0x22 + 0x33 + 0x44 + 0x55)
		for iter := 0; iter < 2; iter++ {
			out, left, err := Call(accounts.InternAddress(addrs[4]), nil, cfg)
			if err != nil {
				t.Fatalf("iter=%d failed: %v", iter, err)
			}
			if len(out) != 32 || out[31] != wantSum {
				t.Fatalf("iter=%d bad output: got %x want tail %02x", iter, out, wantSum)
			}
			t.Logf("parity large-5way-collide iter=%d left=%d out31=%02x", iter, left.Execution, out[31])
		}
		for d := 0; d < 5; d++ {
			v, _ := cfg.State.GetState(accounts.InternAddress(addrs[d]), accounts.ZeroKey)
			if v.Uint64() != 2 {
				t.Fatalf("depth %d slot0=%d want 2", d, v.Uint64())
			}
		}
	})

	// 2. Large CALL / DELEGATECALL / STATICCALL / CALLCODE + revert + CODECOPY + CODESIZE.
	t.Run("MixedLargeCallKindsAndRevert", func(t *testing.T) {
		cfg := newErigonOsakaCfg(t)
		pad := func(prefix []byte, n int, marker byte) []byte {
			b := make([]byte, n)
			for i := 0; i < n-32; i++ {
				b[i] = 0x5b
			}
			copy(b, prefix)
			b[n-1] = marker
			return b
		}
		// Static leaf (8KiB): returns CODESIZE + tail byte.
		staticAddr := common.HexToAddress("0x9201")
		staticPref, _ := hex.DecodeString("386020611fe05f395f51015f5260205ff3") // CODESIZE + MLOAD(tail)
		// Delegate library (12KiB): increments caller's slot0, returns tail byte.
		delAddr := common.HexToAddress("0x9202")
		delPref, _ := hex.DecodeString("5f546001015f556020612fe05f3960205ff3")
		// Reverting large child (16KiB): writes slot0=0x99 then REVERTs with tail word.
		revAddr := common.HexToAddress("0x9203")
		revPref, _ := hex.DecodeString("60995f556020613fe05f3960205ffd")
		// Root (24KiB):
		// 1) STATICCALL staticAddr -> out1
		// 2) DELEGATECALL delAddr -> out2 (modifies root slot0)
		// 3) CALL revAddr -> must fail and revert revAddr slot0, push ok=0
		// 4) CALLCODE delAddr -> out3 and increment root slot0 again
		// 5) Return out1 + out2 + out3 + ok
		rootAddr := common.HexToAddress("0x9204")
		rootPref, _ := hex.DecodeString(fmt.Sprintf(
			"60205f5f5f73%x5afa50"+ // STATICCALL staticAddr -> [0..32]
				"602060205f5f73%x5af450"+ // DELEGATECALL delAddr -> [32..64]
				"602060405f5f5f73%x5af1"+ // CALL revAddr -> ok on stack
				"5f510160205101"+ // ok + [0..32] + [32..64]
				"602060605f5f5f73%x5af250"+ // CALLCODE delAddr -> [96..128]
				"606051015f5260205ff3",
			staticAddr[:], delAddr[:], revAddr[:], delAddr[:],
		))

		for _, item := range []struct {
			a common.Address
			c []byte
		}{
			{staticAddr, pad(staticPref, 8192, 0x13)},
			{delAddr, pad(delPref, 12288, 0x27)},
			{revAddr, pad(revPref, 16384, 0xee)},
			{rootAddr, pad(rootPref, 24576, 0x41)},
		} {
			ia := accounts.InternAddress(item.a)
			_ = cfg.State.CreateAccount(ia, true)
			_ = cfg.State.SetCode(ia, item.c, tracing.CodeChangeUnspecified)
		}

		for iter := 0; iter < 2; iter++ {
			out, left, err := Call(accounts.InternAddress(rootAddr), nil, cfg)
			if err != nil {
				t.Fatalf("iter=%d failed: %v", iter, err)
			}
			var got uint256.Int
			got.SetBytes(out)
			want := uint64(8192 + 0x13 + 2*0x27)
			if got.Uint64() != want {
				t.Fatalf("iter=%d got=%d want=%d", iter, got.Uint64(), want)
			}
			revSlot, _ := cfg.State.GetState(accounts.InternAddress(revAddr), accounts.ZeroKey)
			if !revSlot.IsZero() {
				t.Fatalf("iter=%d reverted child leaked slot0=%v", iter, revSlot)
			}
			t.Logf("parity large-mixed iter=%d left=%d val=%d", iter, left.Execution, got.Uint64())
		}
		rootSlot, _ := cfg.State.GetState(accounts.InternAddress(rootAddr), accounts.ZeroKey)
		if rootSlot.Uint64() != 4 {
			t.Fatalf("root slot0=%d want 4", rootSlot.Uint64())
		}
	})

	// 3. EIP-7702 delegation to an 8KiB contract invoked from a 12KiB caller.
	t.Run("EIP7702DelegatedLargeCode", func(t *testing.T) {
		cfg := newErigonOsakaCfg(t)
		targetAddr := common.HexToAddress("0x9301")
		delegatorAddr := common.HexToAddress("0x9302")
		callerAddr := common.HexToAddress("0x9303")

		targetCode := make([]byte, 8192)
		for i := range targetCode {
			targetCode[i] = 0x5b
		}
		// SLOAD(0)+1 -> SSTORE(0); CODECOPY(0, 8192-32, 32); RETURN(0, 32)
		tPref, _ := hex.DecodeString("5f546001015f556020611fe05f3960205ff3")
		copy(targetCode, tPref)
		targetCode[8191] = 0x7b

		delDesignator := make([]byte, 23)
		delDesignator[0], delDesignator[1], delDesignator[2] = 0xef, 0x01, 0x00
		copy(delDesignator[3:], targetAddr[:])

		callerCode := make([]byte, 12288)
		for i := range callerCode {
			callerCode[i] = 0x5b
		}
		cPref, _ := hex.DecodeString(fmt.Sprintf("60205f5f5f5f73%x5af15060205ff3", delegatorAddr[:]))
		copy(callerCode, cPref)

		for _, item := range []struct {
			a common.Address
			c []byte
		}{
			{targetAddr, targetCode},
			{delegatorAddr, delDesignator},
			{callerAddr, callerCode},
		} {
			ia := accounts.InternAddress(item.a)
			_ = cfg.State.CreateAccount(ia, true)
			_ = cfg.State.SetCode(ia, item.c, tracing.CodeChangeUnspecified)
		}

		for iter := 0; iter < 2; iter++ {
			out, left, err := Call(accounts.InternAddress(callerAddr), nil, cfg)
			if err != nil {
				t.Fatalf("iter=%d failed: %v", iter, err)
			}
			if len(out) != 32 || out[31] != 0x7b {
				t.Fatalf("iter=%d got %x want tail 7b", iter, out)
			}
			t.Logf("parity large-eip7702 iter=%d left=%d out31=%02x", iter, left.Execution, out[31])
		}
		delSlot, _ := cfg.State.GetState(accounts.InternAddress(delegatorAddr), accounts.ZeroKey)
		if delSlot.Uint64() != 2 {
			t.Fatalf("delegator slot0=%d want 2", delSlot.Uint64())
		}
		// Verify EXTCODESIZE on delegator still reports 23 (EIP-7702 raw code).
		checkCode, _ := hex.DecodeString(fmt.Sprintf("73%x3b5f5260205ff3", delegatorAddr[:]))
		checkAddr := common.HexToAddress("0x9304")
		ic := accounts.InternAddress(checkAddr)
		_ = cfg.State.CreateAccount(ic, true)
		_ = cfg.State.SetCode(ic, checkCode, tracing.CodeChangeUnspecified)
		outSz, _, err := Call(ic, nil, cfg)
		if err != nil || len(outSz) != 32 || outSz[31] != 23 {
			t.Fatalf("EXTCODESIZE on delegator: err=%v out=%x", err, outSz)
		}
	})
}
