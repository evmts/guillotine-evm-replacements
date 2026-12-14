package runtime

import (
	"encoding/hex"
	"fmt"
	"github.com/erigontech/erigon/common"
	"github.com/erigontech/erigon/execution/state"
	"github.com/erigontech/erigon/execution/tracing"
	addrutil "github.com/erigontech/erigon/execution/types"
	"github.com/erigontech/erigon/execution/types/accounts"
	"github.com/holiman/uint256"
	"math/big"
	"os"
	"reflect"
	"strings"
	"testing"
)

func TestStatefulBridge(t *testing.T) {
	cfg := &Config{Origin: accounts.InternAddress(common.HexToAddress("0x1234")), Coinbase: accounts.ZeroAddress, GasLimit: 15000000, State: state.New(state.NewNoopReader())}
	setDefaults(cfg)
	cfg.ChainConfig.OsakaTime = new(uint64)
	cfg.ChainConfig.AmsterdamTime = nil
	bytes := func(x string) []byte {
		b, err := hex.DecodeString(x)
		if err != nil {
			t.Fatal(err)
		}
		return b
	}
	deploy := func(init []byte) common.Address {
		code, addr, _, err := Create(init, cfg)
		if err != nil || len(code) == 0 {
			t.Fatal("deployment", err)
		}
		return addr
	}
	install := func(code string) common.Address {
		n := len(code) / 2
		if n > 255 {
			t.Fatal("long code")
		}
		return deploy(bytes(fmt.Sprintf("60%02x600a5f3960%02x5ff3%s", n, n, code)))
	}
	exec := func(addr common.Address, input []byte) ([]byte, uint64, error) {
		b, g, e := Call(accounts.InternAddress(addr), input, cfg)
		return b, g.Execution, e
	}
	call := func(addr common.Address, input string) []byte {
		out, left, err := exec(addr, bytes(input))
		t.Logf("%x %s => %x left %d err %v", addr, input, out, left, err)
		if err != nil {
			t.Fatal(err)
		}
		return out
	}

	fund := func(a common.Address) {
		if err := cfg.State.SetBalance(accounts.InternAddress(a), *uint256.NewInt(50), 0); err != nil {
			t.Fatal(err)
		}
	}
	inspect := func(a common.Address) (bool, uint64, uint64, int) {
		x := accounts.InternAddress(a)
		present, e := cfg.State.Exist(x)
		if e != nil {
			t.Fatal(e)
		}
		n, e := cfg.State.GetNonce(x)
		if e != nil {
			t.Fatal(e)
		}
		b, e := cfg.State.GetBalance(x)
		if e != nil {
			t.Fatal(e)
		}
		l, e := cfg.State.GetCodeSize(x)
		if e != nil {
			t.Fatal(e)
		}
		return present, n, b.Uint64(), l
	}

	// TestEmptyDeploy. A parent first reverts after successful empty deployment.
	// It then retries and commits, followed by a CREATE2 salt collision.
	for _, op := range []string{"5f5f6007f0", "602a5f5f6007f5"} {
		prefix := op + "5f523d60205236"
		factory := install(prefix + fmt.Sprintf("60%02x5760405ffd5b60405ff3", len(prefix)/2+7))
		fund(factory)
		_, nonce, _, _ := inspect(factory)
		prevRefund := cfg.State.GetRefund()
		reverted, left, err := exec(factory, nil)
		if err == nil || left == 0 || len(reverted) != 64 {
			t.Fatal("empty deployment parent revert", err, left, len(reverted))
		}
		addr := common.BytesToAddress(reverted[:32])
		if addr == (common.Address{}) || new(big.Int).SetBytes(reverted[32:]).Sign() != 0 {
			t.Fatal("empty initcode return data")
		}
		if exists, n, b, l := inspect(addr); exists || n != 0 || b != 0 || l != 0 {
			t.Fatal("child survived revert", exists, n, b, l)
		}
		if _, n, b, _ := inspect(factory); n != nonce || b != 50 {
			t.Fatal("parent survived revert", n, b)
		}
		deployed := call(factory, "01")
		if len(deployed) != 64 || string(deployed) != string(reverted) {
			t.Fatal("retry address or return data mismatch")
		}
		if exists, n, b, l := inspect(addr); !exists || n != 1 || b != 7 || l != 0 {
			t.Fatal("child settlement", exists, n, b, l)
		}
		if _, n, b, _ := inspect(factory); n != nonce+1 || b != 43 {
			t.Fatal("factory settlement", n, b)
		}
		if len(op) > 10 {
			if out := call(factory, "01"); len(out) != 64 || new(big.Int).SetBytes(out).Sign() != 0 {
				t.Fatal("salt collision")
			}
			if _, n, b, _ := inspect(factory); n != nonce+2 || b != 43 {
				t.Fatal("collision journal", n, b)
			}
			if exists, n, b, l := inspect(addr); !exists || n != 1 || b != 7 || l != 0 {
				t.Fatal("collision changed child")
			}
		}
		if cfg.State.GetRefund() != prevRefund {
			t.Fatal("empty deployment refund")
		}
		t.Logf("empty initcode %s verified", op)
	}

	// A single CALL sees its caller's pending write and re-enters the same
	// storage context. Parent observes the new value, then either commits or rolls back.
	{
		stateWord := func(a common.Address, i int) uint64 {
			v, e := cfg.State.GetState(accounts.InternAddress(a), accounts.InternKey(common.BigToHash(big.NewInt(int64(i)))))
			if e != nil {
				t.Fatal(e)
			}
			return v.Uint64()
		}
		assertPair := func(b []byte, left, right uint64) {
			if len(b) != 64 || new(big.Int).SetBytes(b[:32]).Uint64() != left || new(big.Int).SetBytes(b[32:]).Uint64() != right {
				t.Fatalf("wrong state pair %x expected %d %d", b, left, right)
			}
		}
		body := "5f545f5260225f5560205ff3"
		jump := fmt.Sprintf("361560%02x57", 5+len(body)/2)
		for _, stop := range []string{"f3", "fd"} {
			parent := install(jump + body + "5b60115f5560205f60015f5f305af1505f5460205260405f" + stop)
			data, _, err := exec(parent, nil)
			assertPair(data, 17, 34)
			if (err != nil) != (stop == "fd") {
				t.Fatal("reentrant status", err)
			}
			if stop == "fd" && stateWord(parent, 0) != 0 || stop == "f3" && stateWord(parent, 0) != 34 {
				t.Fatal("reentrant rollback")
			}
		}
		// Child delegate reads pending parent slot, then writes to the same slot.
		// Warm accesses must survive successful calls, but never a reverted child.
		for _, stop := range []string{"f3", "fd"} {
			target := install("5f545f5260225f55603360015560205f" + stop)
			outer := install(fmt.Sprintf("60115f5560205f5f5f73%x5af4505f5460205260405ff3", target))
			want := uint64(34)
			other := uint64(51)
			if stop == "fd" {
				want = 17
				other = 0
			}
			assertPair(call(outer, ""), 17, want)
			if stateWord(outer, 1) != other || stateWord(target, 0) != 0 {
				t.Fatal("delegate storage context")
			}
		}
		writer := install("60225f5500")
		deny := install(fmt.Sprintf("60115f555f5f5f5f73%x5afa5f525f5460205260405ff3", writer))
		assertPair(call(deny, ""), 0, 17)
		if stateWord(writer, 0) != 0 {
			t.Fatal("static write")
		}
		// SSTORE sentry and dynamic OOG. No state must escape either failure.
		for _, gas := range []uint64{2305, 2306, 22104, 22105} {
			w := install("60225f5500")
			cfg.GasLimit = gas
			_, left, err := exec(w, nil)
			cfg.GasLimit = 15000000
			if (err == nil) != (gas == 22105) || left != 0 || stateWord(w, 0) != map[bool]uint64{true: 34}[gas == 22105] {
				t.Fatalf("SSTORE threshold gas %d left %d err %v", gas, left, err)
			}
		}
		// More unique keys than a 64-entry publication buffer. Check every key
		// externally on commit and rollback, and reread the oldest item in-frame.
		cfg.GasLimit = 500000000
		for _, stop := range []string{"f3", "fd"} {
			pressureStore := install("6120005b808055600190038060035750612000545f5260015460205260405f" + stop)
			if os.Getenv("WB_BAD") == "1" {
				if err := os.Setenv("WB_TEST_ARM", "1"); err != nil {
					t.Fatal(err)
				}
				var failed bool
				func() {
					defer func() { x := recover(); failed = x != nil && strings.Contains(fmt.Sprint(x), "invalid EVMC result") }()
					_, _, _ = exec(pressureStore, nil)
				}()
				if !failed {
					t.Fatal("expected late publication failure")
				}
				for j := 1; j <= 8192; j++ {
					if stateWord(pressureStore, j) != 0 {
						t.Fatal("bad slot rollback", j)
					}
				}
				t.Log("partial publication rejected and rolled back")
				return
			}
			out, _, err := exec(pressureStore, nil)
			if (err != nil) != (stop == "fd") {
				t.Fatal("pressure status", err)
			}
			assertPair(out, 8192, 1)
			for i := 1; i <= 8192; i++ {
				want := uint64(i)
				if stop == "fd" {
					want = 0
				}
				if got := stateWord(pressureStore, i); got != want {
					t.Fatalf("slot %d got %d want %d", i, got, want)
				}
			}
		}
		cfg.GasLimit = 15000000
		t.Log("storage pressure commit and rollback, sentry, static, delegate and reentrancy passed")
	}
	// Reverted child state and transient data must not leak to a second invocation.
	child := install("3615601057602a5f5560775f5d5f5ffd5b5f545f525f5c60205260405ff3")
	parent := install(fmt.Sprintf("5f5f60015f5f73%x5af15f5260205ff3", child))
	if new(big.Int).SetBytes(call(parent, "")).Sign() != 0 {
		t.Fatal("child did not revert")
	}
	if b := call(child, ""); len(b) != 64 || new(big.Int).SetBytes(b).Sign() != 0 {
		t.Fatal("reverted child writes")
	}
	// Identity precompile and nested returndata.
	identity := install("602a5f5260205f60205f60045afa5060205ff3")
	if new(big.Int).SetBytes(call(identity, "")).Uint64() != 42 {
		t.Fatal("identity")
	}
	// EIP-2200/2929/3529. A zero slot set then restored in the same frame.
	reset := install("60015f555f5f5500")
	before := cfg.State.GetRefund()
	call(reset, "")
	if got := cfg.State.GetRefund() - before; got != 19900 {
		t.Fatalf("restored slot refund %d", got)
	}
	// Delegate into a child that writes persistent and transient slots then reverts.
	// The parent immediately reads both slots in the same transaction.
	delegate := install(fmt.Sprintf("5f5f60015f73%x5af4505f545f525f5c60205260405ff3", child))
	if b := call(delegate, ""); len(b) != 64 || new(big.Int).SetBytes(b).Sign() != 0 {
		t.Fatal("delegate journal")
	}
	// A nested CREATE deploys runtime code that returns 42.
	inner := "6008600a5f3960085ff3602a5f5260205ff3"
	factory := install("601260115f3960125f5ff05f5260205ff3" + inner)
	address := call(factory, "")
	if len(address) != 32 || new(big.Int).SetBytes(address).Sign() == 0 {
		t.Fatal("nested create")
	}
	if new(big.Int).SetBytes(call(common.BytesToAddress(address), "")).Uint64() != 42 {
		t.Fatal("deployed runtime")
	}
	kill := install("611234ff")
	call(kill, "")
	raw, err := os.ReadFile(os.Getenv("TOKEN_INIT"))
	if err != nil {
		t.Fatal(err)
	}
	token := deploy(bytes(strings.TrimSpace(string(raw))))
	call(token, "30627b7c")
	bal := func(who int) *big.Int { return new(big.Int).SetBytes(call(token, fmt.Sprintf("70a08231%064x", who))) }
	initial := bal(0x1234)
	if initial.Sign() == 0 {
		t.Fatal("no minted balance")
	}
	nlogs := len(cfg.State.Logs())
	if new(big.Int).SetBytes(call(token, fmt.Sprintf("a9059cbb%064x%064x", 0x5678, 7))).Uint64() != 1 {
		t.Fatal("transfer")
	}
	if len(cfg.State.Logs()) != nlogs+1 || bal(0x5678).Uint64() != 7 || bal(0x1234).Cmp(new(big.Int).Sub(initial, big.NewInt(7))) != 0 {
		t.Fatal("balance or logs")
	}

	// The EVM must charge authority and delegate, but execute ADDRESS in authority context.
	target := install("305f5260205ff3")
	authority := common.HexToAddress("0xabcdef")
	designator := append([]byte{0xef, 1, 0}, target[:]...)
	if err := cfg.State.SetCode(accounts.InternAddress(authority), designator, 0); err != nil {
		t.Fatal(err)
	}
	outer := install(fmt.Sprintf("60205f5f5f5f73%x5af15060205ff3", authority))
	if common.BytesToAddress(call(outer, "")) != authority {
		t.Fatal("delegation lost authority")
	}
	wide := new(big.Int).Lsh(big.NewInt(1), 192)
	cfg.ChainConfig.ChainID.SetFromBig(wide)
	chain := install("465f5260205ff3")
	if new(big.Int).SetBytes(call(chain, "")).Cmp(wide) != 0 {
		t.Fatal("CHAINID truncated")
	}
	// Recurse with enough gas to reach the protocol limit, far beyond 64 frames.
	recursive := install("5f5f5f5f5f305af15000")
	cfg.GasLimit = 1 << 58
	call(recursive, "")

	cfg.GasLimit = 15000000
	cfg.ChainConfig.PragueTime = new(uint64)
	transient := install("602a5f5d5f5c5f5260205ff3")
	if new(big.Int).SetBytes(call(transient, "")).Uint64() != 42 {
		t.Fatal("Cancun transient storage")
	}
	clz := install("60011e5f5260205ff3")
	cfg.ChainConfig.PragueTime = new(uint64)
	cfg.ChainConfig.OsakaTime = new(uint64)
	if new(big.Int).SetBytes(call(clz, "")).Uint64() != 255 {
		t.Fatal("Osaka CLZ")
	}

	// Explicit opcode tracing must never silently return a synthetic trace.
	traceFactory := install("5f5f5ff000")
	cfg.EVMConfig.Tracer = &tracing.Hooks{}
	hook := reflect.ValueOf(&cfg.EVMConfig.Tracer.OnOpcode).Elem()
	traced := 0
	hook.Set(reflect.MakeFunc(hook.Type(), func([]reflect.Value) []reflect.Value { traced++; return nil }))
	if os.Getenv("BENCH_MODE") == "stock" {
		_, _, traceErr := exec(traceFactory, nil)
		if traceErr != nil || traced == 0 {
			t.Fatal("stock opcode hook missing", traceErr, traced)
		}
	} else {
		func() {
			defer func() {
				if fmt.Sprint(recover()) != "unsupported fork or trace configuration" || traced != 0 {
					t.Fatal("traced replacement did not reject")
				}
			}()
			_, _, _ = exec(traceFactory, nil)
		}()
	}
	t.Logf("opcode hooks %d", traced)
}

func TestLiveAccounts(t *testing.T) {
	cfg := &Config{Origin: accounts.InternAddress(common.HexToAddress("0x1234")), Coinbase: accounts.ZeroAddress, GasLimit: 15000000, State: state.New(state.NewNoopReader())}
	setDefaults(cfg)
	cfg.ChainConfig.OsakaTime = new(uint64)
	cfg.ChainConfig.AmsterdamTime = nil
	bytes := func(x string) []byte {
		b, err := hex.DecodeString(x)
		if err != nil {
			t.Fatal(err)
		}
		return b
	}
	deploy := func(init []byte) common.Address {
		code, addr, _, err := Create(init, cfg)
		if err != nil || len(code) == 0 {
			t.Fatal("deployment", err)
		}
		return addr
	}
	install := func(code string) common.Address {
		n := len(code) / 2
		if n > 255 {
			t.Fatal("long code")
		}
		return deploy(bytes(fmt.Sprintf("60%02x600a5f3960%02x5ff3%s", n, n, code)))
	}
	exec := func(addr common.Address, input []byte) ([]byte, uint64, error) {
		b, g, e := Call(accounts.InternAddress(addr), input, cfg)
		return b, g.Execution, e
	}
	fund := func(a common.Address) {
		if err := cfg.State.SetBalance(accounts.InternAddress(a), *uint256.NewInt(50), 0); err != nil {
			t.Fatal(err)
		}
	}
	inspect := func(a common.Address) (bool, uint64, uint64, int) {
		x := accounts.InternAddress(a)
		present, e := cfg.State.Exist(x)
		if e != nil {
			t.Fatal(e)
		}
		n, e := cfg.State.GetNonce(x)
		if e != nil {
			t.Fatal(e)
		}
		b, e := cfg.State.GetBalance(x)
		if e != nil {
			t.Fatal(e)
		}
		l, e := cfg.State.GetCodeSize(x)
		if e != nil {
			t.Fatal(e)
		}
		return present, n, b.Uint64(), l
	}

	// Pre-read an absent recipient, the child, this account and the expected CREATE
	// destination. Child sends 7 to recipient and 3 to caller (reentrant empty call),
	// then installs one STOP byte. Both reverts must restore the outer host state.
	for i, mode := range []string{"commit", "child-revert", "parent-revert"} {
		recipient := common.HexToAddress(fmt.Sprintf("0xabc00%d", i))
		push := func(a common.Address) string { return fmt.Sprintf("73%x", a[:]) }
		transfer := func(to string, n int) string { return fmt.Sprintf("5f5f5f5f60%02x%s5af150", n, to) }
		sub := transfer(push(recipient), 7) + transfer("33", 3) + "6360015ff35f526004601c5ff050"
		if mode == "child-revert" {
			sub += "5f5ffd"
		} else {
			sub += "00"
		}
		child := install(sub)
		fund(child)
		_, nonce, _, _ := inspect(child)
		created := addrutil.CreateAddress(child, nonce)
		if ok, _, _, _ := inspect(created); ok {
			t.Fatal("preexisting CREATE destination")
		}
		if ok, _, _, _ := inspect(recipient); ok {
			t.Fatal("preexisting recipient")
		}
		reads := []string{push(recipient) + "31", "47", push(child) + "31", push(created) + "3b"}
		body := "36600557005b"
		for _, op := range reads {
			body += op + "50"
		}
		body += "5f5f5f5f5f" + push(child) + "5af15f52"
		for j, op := range reads {
			body += op + fmt.Sprintf("60%02x52", 32*(j+1))
		}
		body += "60a05f"
		if mode == "parent-revert" {
			body += "fd"
		} else {
			body += "f3"
		}
		parent := install(body)
		fund(parent)
		out, left, err := exec(parent, []byte{1})
		if (err != nil) != (mode == "parent-revert") || len(out) != 160 {
			t.Fatalf("%s unexpected output %x error %v", mode, out, err)
		}
		want := []uint64{1, 7, 53, 40, 1}
		if mode == "child-revert" {
			want = []uint64{0, 0, 50, 50, 0}
		}
		for j, w := range want {
			if x := new(big.Int).SetBytes(out[j*32 : (j+1)*32]); x.Cmp(new(big.Int).SetUint64(w)) != 0 {
				t.Fatalf("%s field %d got %s want %d", mode, j, x, w)
			}
		}
		exists, _, balance, _ := inspect(recipient)
		_, _, callerBal, _ := inspect(parent)
		_, n, childBal, _ := inspect(child)
		hasCode, _, _, size := inspect(created)
		if mode == "commit" {
			if !exists || balance != 7 || callerBal != 53 || childBal != 40 || n != nonce+1 || !hasCode || size != 1 {
				t.Fatal("missing host commit")
			}
		} else if exists || balance != 0 || callerBal != 50 || childBal != 50 || n != nonce || hasCode || size != 0 {
			t.Fatal("missing host rollback", mode)
		}
		t.Logf("live %s gas-left=%d values=%v host-balance=%d/%d/%d code-size=%d", mode, left, want, balance, callerBal, childBal, size)
	}
}
