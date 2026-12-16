// Command witness executes Osaka Engine payloads, each with its own Geth RLP
// witness. Build it from the prepared Geth module, then use the pair driver.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"time"

	"github.com/ethereum/go-ethereum/beacon/engine"
	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/common/hexutil"
	"github.com/ethereum/go-ethereum/consensus"
	"github.com/ethereum/go-ethereum/consensus/beacon"
	"github.com/ethereum/go-ethereum/consensus/ethash"
	"github.com/ethereum/go-ethereum/core"
	"github.com/ethereum/go-ethereum/core/state"
	"github.com/ethereum/go-ethereum/core/stateless"
	"github.com/ethereum/go-ethereum/core/types"
	"github.com/ethereum/go-ethereum/core/vm"
	"github.com/ethereum/go-ethereum/core/vm/stateful"
	"github.com/ethereum/go-ethereum/params"
	"github.com/ethereum/go-ethereum/rlp"
	"github.com/ethereum/go-ethereum/triedb"
)

// An incomplete BLOCKHASH lookup must fail the replay even if the EVM
// happened to ignore the returned zero.
type history struct {
	headers []*types.Header
	engine  consensus.Engine
	missing bool
}

func (c *history) Config() *params.ChainConfig  { return params.MainnetChainConfig }
func (c *history) Engine() consensus.Engine     { return c.engine }
func (c *history) CurrentHeader() *types.Header { return c.headers[0] }
func (c *history) GetHeaderByNumber(n uint64) *types.Header {
	top := c.CurrentHeader().Number.Uint64()
	if n <= top && top-n < uint64(len(c.headers)) {
		return c.headers[top-n]
	}
	c.missing = true
	return nil
}
func (c *history) GetHeaderByHash(h common.Hash) *types.Header {
	for _, v := range c.headers {
		if v.Hash() == h {
			return v
		}
	}
	c.missing = true
	return nil
}
func (c *history) GetHeader(h common.Hash, n uint64) *types.Header {
	v := c.GetHeaderByNumber(n)
	if v != nil && v.Hash() == h {
		return v
	}
	c.missing = true
	return nil
}

func payload(data []byte) (*types.Block, error) {
	var call struct {
		Method string
		Params []json.RawMessage
	}
	if err := json.Unmarshal(data, &call); err != nil {
		return nil, err
	}
	if call.Method != "engine_newPayloadV4" || len(call.Params) != 4 {
		return nil, errors.New("expected newPayloadV4")
	}
	var p engine.ExecutableData
	var hashes []common.Hash
	var parent *common.Hash
	var wire []hexutil.Bytes
	for i, dst := range []any{&p, &hashes, &parent, &wire} {
		if err := json.Unmarshal(call.Params[i], dst); err != nil {
			return nil, fmt.Errorf("parameter %d: %w", i, err)
		}
	}
	if hashes == nil || parent == nil || wire == nil {
		return nil, errors.New("missing versioned hashes, beacon root or requests")
	}
	requests := make([][]byte, len(wire))
	for i, v := range wire {
		requests[i] = v
	}
	return engine.ExecutableDataToBlock(p, hashes, parent, requests)
}

type timings struct {
	Process  int64 `json:"process_ns"`
	Validate int64 `json:"validate_ns"`
}

func verify(b *types.Block, w *stateless.Witness, elapsed *timings) error {
	if len(w.Headers) == 0 {
		return errors.New("missing parent")
	}
	child := b.Header()
	for _, h := range w.Headers {
		if h == nil || h.Number == nil || !h.Number.IsUint64() || child.Number.Sign() == 0 || child.Number.Uint64()-1 != h.Number.Uint64() || child.ParentHash != h.Hash() {
			return errors.New("witness ancestry mismatch")
		}
		child = h
	}
	c := &history{headers: w.Headers, engine: beacon.New(ethash.NewFaker())}
	mem := w.MakeHashDB()
	defer mem.Close()
	nodes := triedb.NewDatabase(mem, triedb.HashDefaults)
	defer nodes.Close()
	db, err := state.New(w.Root(), state.NewDatabase(nodes, state.NewCodeDB(mem)))
	if err != nil {
		return err
	}
	// The full validation path also checks the requests hash, gas used and
	// bloom. No network reader or synthetic state is available here.
	cfg := vm.Config{DisableParallelExecution: true}
	var start time.Time
	if elapsed != nil {
		start = time.Now()
	}
	res, err := core.NewStateProcessor(c).Process(context.Background(), b, db, nil, nil, cfg, nil, nil)
	if err != nil {
		return err
	}
	if elapsed != nil {
		elapsed.Process = time.Since(start).Nanoseconds()
	}
	if c.missing {
		return errors.New("incomplete block history")
	}
	if elapsed != nil {
		start = time.Now()
	}
	if err := core.NewBlockValidator(c.Config(), nil).ValidateState(b, db, res, false, nil); err != nil {
		return err
	}
	if elapsed != nil {
		elapsed.Validate = time.Since(start).Nanoseconds()
	}
	return db.Error()
}

func run(payloadPath, witnessPath string, timed bool) error {
	data, err := os.ReadFile(payloadPath)
	if err != nil {
		return err
	}
	b, err := payload(data)
	if err != nil {
		return err
	}
	raw, err := os.ReadFile(witnessPath)
	if err != nil {
		return err
	}
	var w stateless.Witness
	if err := rlp.DecodeBytes(raw, &w); err != nil {
		return err
	}
	var elapsed *timings
	if timed {
		elapsed = new(timings)
	}
	if err := verify(b, &w, elapsed); err != nil {
		return err
	}
	stats, err := stateful.ExecutionStats()
	if err != nil {
		return err
	}
	// This legacy counter only covers the calling OS thread. Go may
	// migrate between threads, so it cannot describe a whole block.
	delete(stats, "tier1_entries")
	out := map[string]any{
		"number": b.NumberU64(), "hash": b.Hash(), "transactions": len(b.Transactions()), "gasUsed": b.GasUsed(),
		"stateRoot": b.Root(), "receiptsRoot": b.ReceiptHash(), "replacement": stateful.Replacement, "stats": stats,
	}
	if timed {
		out["timing"] = elapsed
	}
	return json.NewEncoder(os.Stdout).Encode(out)
}

func main() {
	args := os.Args[1:]
	timed := len(args) > 0 && args[0] == "--timed"
	if timed {
		args = args[1:]
	}
	if len(args) == 0 || len(args)%2 != 0 {
		fmt.Fprintln(os.Stderr, "usage: witness [--timed] payload.json witness.rlp [payload.json witness.rlp ...]")
		os.Exit(1)
	}
	for i := 0; i < len(args); i += 2 {
		if err := run(args[i], args[i+1], timed); err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
	}
}
