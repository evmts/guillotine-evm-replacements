package main

import (
	"encoding/json"
	"math/big"
	"os"

	"github.com/ethereum/go-ethereum/beacon/engine"
	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/consensus/beacon"
	"github.com/ethereum/go-ethereum/consensus/ethash"
	"github.com/ethereum/go-ethereum/core"
	"github.com/ethereum/go-ethereum/core/types"
	"github.com/ethereum/go-ethereum/crypto"
	"github.com/ethereum/go-ethereum/params"
)

func write(name string, x any) {
	b, e := json.Marshal(x)
	if e != nil {
		panic(e)
	}
	if e = os.WriteFile(name, b, 0644); e != nil {
		panic(e)
	}
}

func main() {
	cfg := *params.MergedTestChainConfig
	cfg.ChainID = big.NewInt(188916)
	cfg.OsakaTime = nil
	alloc := types.GenesisAlloc{}
	for addr, code := range map[common.Address][]byte{
		params.BeaconRootsAddress:        params.BeaconRootsCode,
		params.HistoryStorageAddress:     params.HistoryStorageCode,
		params.WithdrawalQueueAddress:    params.WithdrawalQueueCode,
		params.ConsolidationQueueAddress: params.ConsolidationQueueCode,
	} {
		alloc[addr] = types.Account{Balance: new(big.Int), Nonce: 1, Code: code}
	}
	// Independent synthetic senders and storage keys per transaction.
	var txs []*types.Transaction
	sizes := []int{4, 5, 32, 128, 384}
	total := 0
	for _, n := range sizes {
		total += n
	}
	target := common.HexToAddress("0xDeadBeef1666")
	alloc[target] = types.Account{Balance: new(big.Int), Nonce: 1, Code: common.FromHex("33546001018033555f5260205ff3")}
	for i := 0; i < total; i++ {
		key, err := crypto.ToECDSA(crypto.Keccak256([]byte("synthetic-prewarm16"), big.NewInt(int64(i+1)).Bytes()))
		if err != nil {
			panic(err)
		}
		addr := crypto.PubkeyToAddress(key.PublicKey)
		alloc[addr] = types.Account{Balance: big.NewInt(1000000000000000000)}
		txs = append(txs, types.MustSignNewTx(key, types.LatestSigner(&cfg), &types.LegacyTx{To: &target, Gas: 100000, GasPrice: big.NewInt(2000000000)}))
	}
	g := &core.Genesis{Config: &cfg, Alloc: alloc, GasLimit: 50000000, Difficulty: new(big.Int), BaseFee: big.NewInt(1000000000), Timestamp: 100}
	write("genesis.json", g)
	db, blocks, receipts := core.GenerateChainWithGenesis(g, beacon.New(ethash.NewFaker()), len(sizes), func(i int, b *core.BlockGen) {
		b.SetPoS()
		b.SetParentBeaconRoot(common.BigToHash(big.NewInt(int64(i + 1))))
		for _, tx := range txs[:sizes[i]] {
			b.AddTx(tx)
		}
		txs = txs[sizes[i]:]
	})
	defer db.Close()
	var all []any
	for i, b := range blocks {
		for _, r := range receipts[i] {
			if r.Status != 1 {
				panic("failed")
			}
		}
		p := engine.BlockToExecutableData(b, new(big.Int), nil, nil).ExecutionPayload
		all = append(all, map[string]any{"block": b.Hash(), "payload": p, "beacon": b.BeaconRoot(), "count": sizes[i]})
	}
	write("blocks.json", all)
}
