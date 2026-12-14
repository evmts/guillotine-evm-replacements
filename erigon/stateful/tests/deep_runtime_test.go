package runtime

import (
	"encoding/hex"
	"fmt"
	"testing"

	"github.com/erigontech/erigon/common"
	"github.com/erigontech/erigon/execution/state"
	"github.com/erigontech/erigon/execution/types/accounts"
)

func TestNestedWorkerJournal(t *testing.T) {
	for _, mode := range []string{"commit", "revert", "caller-revert", "static", "delegate", "failed-store"} {
		cfg := &Config{
			Origin:   accounts.InternAddress(common.HexToAddress("0x1234")),
			Coinbase: accounts.ZeroAddress,
			GasLimit: 15000000,
			State:    state.New(state.NewNoopReader()),
		}
		setDefaults(cfg)
		cfg.ChainConfig.OsakaTime = new(uint64)
		cfg.ChainConfig.AmsterdamTime = nil
		install := func(code string) common.Address {
			init, err := hex.DecodeString(fmt.Sprintf("60%02x600a5f3960%02x5ff3%s", len(code)/2, len(code)/2, code))
			if err != nil {
				t.Fatal(err)
			}
			_, a, _, err := Create(init, cfg)
			if err != nil {
				t.Fatal(err)
			}
			return a
		}
		code := "602a5f555f545f5260205ff3"
		if mode == "revert" {
			code = "602a5f555f545f5260205ffd"
		}
		if mode == "failed-store" {
			code = "602a5f55fe"
		}
		leaf := install(code)
		a := leaf
		var parent common.Address
		for i := 0; i < 4; i++ {
			prefix, suffix := "60205f5f5f5f", "f1"
			if i == 0 && mode == "delegate" {
				prefix, suffix = "60205f5f5f", "f4"
			}
			if i == 0 && mode == "static" {
				prefix, suffix = "60205f5f5f", "fa"
			}
			tail := "5060205ff3"
			if i == 0 && mode == "caller-revert" {
				tail = "5060205ffd"
			}
			a = install(fmt.Sprintf("%s73%x5a%s%s", prefix, a[:], suffix, tail))
			if i == 0 {
				parent = a
			}
		}
		for n := 0; n < 3; n++ {
			out, left, err := Call(accounts.InternAddress(a), nil, cfg)
			if err != nil || len(out) != 32 {
				t.Fatal(mode, err, len(out))
			}
			leafVal, err := cfg.State.GetState(accounts.InternAddress(leaf), accounts.InternKey(common.Hash{}))
			if err != nil {
				t.Fatal(err)
			}
			parentVal, err := cfg.State.GetState(accounts.InternAddress(parent), accounts.InternKey(common.Hash{}))
			if err != nil {
				t.Fatal(err)
			}
			lv := leafVal.Bytes32()[31]
			pv := parentVal.Bytes32()[31]
			if (lv == 42) != (mode == "commit") || (pv == 42) != (mode == "delegate") {
				t.Fatalf("incorrect journal %s: %d %d", mode, lv, pv)
			}
			t.Logf("deep %s %d gas=%d result=%x values=%d,%d refund=%d", mode, n, left.Execution, out, lv, pv, cfg.State.GetRefund())
		}
	}
}
