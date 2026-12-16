// Copyright 2024 The Erigon Authors
// This file is part of Erigon.
//
// Erigon is free software: you can redistribute it and/or modify
// it under the terms of the GNU Lesser General Public License as published by
// the Free Software Foundation, either version 3 of the License, or
// (at your option) any later version.
//
// Erigon is distributed in the hope that it will be useful,
// but WITHOUT ANY WARRANTY; without even the implied warranty of
// MERCHANTABILITY or FITNESS FOR A PARTICULAR PURPOSE. See the
// GNU Lesser General Public License for more details.
//
// You should have received a copy of the GNU Lesser General Public License
// along with Erigon. If not, see <http://www.gnu.org/licenses/>.

package state

import (
	"bytes"
	"errors"
	"fmt"
	"slices"

	"github.com/erigontech/erigon/common"
	"github.com/erigontech/erigon/common/dbg"
	"github.com/erigontech/erigon/common/empty"
	"github.com/erigontech/erigon/common/hexutil"
	"github.com/erigontech/erigon/execution/tracing"
	"github.com/erigontech/erigon/execution/types"
	"github.com/erigontech/erigon/execution/types/accounts"
	"github.com/holiman/uint256"
)

// GuillotineChange mirrors stateful.Change for zero-copy batched writeback.
type GuillotineChange struct {
	Key, Expected, Value [32]byte
}

// GuillotineAccount caches a resolved serial-mode *stateObject across
// root/direct call entry, storage read, writeback publish, and create commit.
// Pure Go pointer; never crosses CGO.
type GuillotineAccount struct {
	so *stateObject
}

// Valid reports whether the cached account handle is non-nil.
func (a GuillotineAccount) Valid() bool {
	return a.so != nil
}

const (
	guillotineUndoStorage      uint8 = 1
	guillotineUndoLog          uint8 = 2
	guillotineUndoNonce        uint8 = 3
	guillotineUndoCreateObject uint8 = 4
	guillotineUndoEmptyCode    uint8 = 5
)

// GuillotineAccessUndo records a reversible access-list insertion tagged with
// ibs.journal.length() at the instant of mutation for exact LIFO merge-unwind.
type GuillotineAccessUndo struct {
	addr accounts.Address
	slot accounts.StorageKey
	jLen int32
	kind uint8 // 0 = addAddress, 1 = addSlot
	_    [3]byte
}

// GuillotineStateUndo records a reversible serial state mutation tagged with
// ibs.journal.length() at the instant of mutation for exact LIFO merge-unwind.
type GuillotineStateUndo struct {
	addr accounts.Address
	key  accounts.StorageKey
	prev uint256.Int
	aux  uint64
	jLen int32
	kind uint8
	_    [3]byte
}

// GuillotineTxUndo owns per-call reversible undo logs backed by inline pool
// buffers, automatically overflowing to the heap on large outlier transactions.
// Active only on serial, untraced, non-RestoreState depth-0 EVM.Call when no
// outer snapshot exists prior to EVM.Call's own PushSnapshot.
type GuillotineTxUndo struct {
	access    []GuillotineAccessUndo
	state     []GuillotineStateUndo
	accessBuf [128]GuillotineAccessUndo
	stateBuf  [64]GuillotineStateUndo
}

// Init binds the slice headers to the inline backing buffers.
func (u *GuillotineTxUndo) Init() {
	u.access = u.accessBuf[:0]
	u.state = u.stateBuf[:0]
}

// Marks returns the current access-list and state undo stack watermarks.
func (u *GuillotineTxUndo) Marks() (int, int) {
	return len(u.access), len(u.state)
}

// HasEntries reports whether any undo entry was recorded during the call.
func (u *GuillotineTxUndo) HasEntries() bool {
	return len(u.access) > 0 || len(u.state) > 0
}

// IsClean reports whether both slices are empty and bound to their inline buffers.
func (u *GuillotineTxUndo) IsClean() bool {
	return len(u.access) == 0 && len(u.state) == 0 && cap(u.access) == len(u.accessBuf) && cap(u.state) == len(u.stateBuf)
}

// Clear drops references held by the inline arrays even when append spilled
// onto the heap and a subsequent revert truncated the heap slices to zero.
func (u *GuillotineTxUndo) Clear() {
	if cap(u.access) > len(u.accessBuf) {
		clear(u.accessBuf[:])
		u.access = u.accessBuf[:0]
	} else if len(u.access) != 0 {
		clear(u.access)
		u.access = u.access[:0]
	}
	if cap(u.state) > len(u.stateBuf) {
		clear(u.stateBuf[:])
		u.state = u.stateBuf[:0]
	} else if len(u.state) != 0 {
		clear(u.state)
		u.state = u.state[:0]
	}
}

func (ibs *IntraBlockState) GuillotineObservesStorage() bool {
	t := ibs.tracingHooks
	return t != nil && (t.OnStorageChange != nil || t.OnBalanceChange != nil || t.OnNonceChange != nil || t.OnNonceChangeV2 != nil || t.OnCodeChange != nil || t.OnCodeChangeV2 != nil)
}

// GuillotineHasSnapshots reports whether any snapshot is currently active.
func (ibs *IntraBlockState) GuillotineHasSnapshots() bool {
	return len(ibs.revisions.valid) != 0
}

// GuillotineCanUseTxUndo reports whether IntraBlockState is in serial,
// materialized, untraced mode compatible with call-scoped GuillotineTxUndo.
func (ibs *IntraBlockState) GuillotineCanUseTxUndo() bool {
	return ibs.versionMap == nil && !ibs.noMaterialize && ibs.tracingHooks == nil && !ibs.trace && !dbg.TraceTransactionIO
}

// GuillotineCommitTxUndo advances the journal epoch when a root EVM.Call
// commits with call-scoped undo entries so ReadStamp() stays monotonic.
func (ibs *IntraBlockState) GuillotineCommitTxUndo(hadEntries bool) {
	if hadEntries {
		ibs.journal.epoch++
	}
}

// GuillotineApplyRootRefund applies a root-frame refund delta directly when
// root EVM.Call owns the sole snapshot and is committing (no outer snapshot
// can revert it), keeping refund counter and ReadStamp() exact without
// appending an unreachable journalEntry.
func (ibs *IntraBlockState) GuillotineApplyRootRefund(delta int64) error {
	if delta < 0 {
		gas := uint64(-delta)
		if gas > ibs.refund {
			return errors.New("refund counter below zero")
		}
		ibs.refund -= gas
	} else if delta > 0 {
		ibs.refund += uint64(delta)
	}
	ibs.journal.epoch++
	return nil
}

// GuillotineRevertUndo unwinds GuillotineTxUndo and ibs.journal.entries in
// exact global reverse LIFO order using each undo entry's recorded jLen
// watermark, then truncates revisions and bumps ibs.journal.epoch.
func (ibs *IntraBlockState) GuillotineRevertUndo(u *GuillotineTxUndo, targetJLen, targetRevLen, targetAccessLen, targetStateLen int) {
	ibs.revisions.valid = ibs.revisions.valid[:targetRevLen]
	al := u.access
	sl := u.state
	aIdx := len(al)
	sIdx := len(sl)
	jIdx := len(ibs.journal.entries)
	changed := jIdx > targetJLen || aIdx > targetAccessLen || sIdx > targetStateLen

	for jIdx > targetJLen || aIdx > targetAccessLen || sIdx > targetStateLen {
		for aIdx > targetAccessLen && int(al[aIdx-1].jLen) >= jIdx {
			aIdx--
			e := &al[aIdx]
			if e.kind == 0 {
				ibs.accessList.DeleteAddress(e.addr)
			} else {
				ibs.accessList.DeleteSlot(e.addr, e.slot)
			}
		}
		for sIdx > targetStateLen && int(sl[sIdx-1].jLen) >= jIdx {
			sIdx--
			ibs.revertStateUndoEntry(&sl[sIdx])
		}
		if jIdx > targetJLen {
			jIdx--
			je := &ibs.journal.entries[jIdx]
			if err := je.revert(ibs); err != nil {
				panic(fmt.Sprintf("journal: revert of kind %d failed: %v", je.kind, err))
			}
			if addr, isdirty := je.dirtied(); isdirty {
				if ibs.journal.dirties[addr]--; ibs.journal.dirties[addr] == 0 {
					delete(ibs.journal.dirties, addr)
				}
			}
			*je = journalEntry{}
		}
	}
	ibs.journal.entries = ibs.journal.entries[:targetJLen]
	if aIdx < len(al) {
		clear(al[aIdx:])
		u.access = al[:aIdx]
	}
	if sIdx < len(sl) {
		clear(sl[sIdx:])
		u.state = sl[:sIdx]
	}
	if changed {
		ibs.journal.epoch++
	}
}

func (ibs *IntraBlockState) revertStateUndoEntry(e *GuillotineStateUndo) {
	switch e.kind {
	case guillotineUndoStorage:
		if so, ok := ibs.stateObjects[e.addr]; ok {
			so.setState(e.key, e.prev)
		} else {
			obj, err := ibs.getStateObject(e.addr, false)
			if err != nil {
				panic(err)
			}
			if obj != nil {
				obj.setState(e.key, e.prev)
			}
		}
		if ibs.journal.dirties[e.addr]--; ibs.journal.dirties[e.addr] == 0 {
			delete(ibs.journal.dirties, e.addr)
		}
	case guillotineUndoLog:
		ibs.logs.revertLast(int(e.aux))
	case guillotineUndoNonce:
		if so, ok := ibs.stateObjects[e.addr]; ok {
			so.setNonce(e.aux)
		} else {
			obj, err := ibs.getStateObject(e.addr, false)
			if err != nil {
				panic(err)
			}
			if obj != nil {
				obj.setNonce(e.aux)
			}
		}
		if ibs.journal.dirties[e.addr]--; ibs.journal.dirties[e.addr] == 0 {
			delete(ibs.journal.dirties, e.addr)
		}
	case guillotineUndoCreateObject:
		if so, ok := ibs.stateObjects[e.addr]; ok {
			so.release()
		}
		delete(ibs.stateObjects, e.addr)
		delete(ibs.stateObjectsDirty, e.addr)
		if ibs.journal.dirties[e.addr]--; ibs.journal.dirties[e.addr] == 0 {
			delete(ibs.journal.dirties, e.addr)
		}
	case guillotineUndoEmptyCode:
		if so, ok := ibs.stateObjects[e.addr]; ok {
			so.setCode(accounts.EmptyCode)
		} else {
			obj, err := ibs.getStateObject(e.addr, false)
			if err != nil {
				panic(err)
			}
			if obj != nil {
				obj.setCode(accounts.EmptyCode)
			}
		}
		if ibs.journal.dirties[e.addr]--; ibs.journal.dirties[e.addr] == 0 {
			delete(ibs.journal.dirties, e.addr)
		}
	default:
		panic(fmt.Sprintf("guillotine undo: unknown kind %d", e.kind))
	}
}

// GuillotineMarkNonRevAccess marks addr as non-revertably accessed in a single
// map write (avoiding MarkAddressAccess's read-then-write check when revertable
// is false).
func (ibs *IntraBlockState) GuillotineMarkNonRevAccess(addr accounts.Address) {
	if !ibs.recordAccess {
		return
	}
	if ibs.versionedReads.access == nil {
		ibs.versionedReads.access = make(AccessSet)
	}
	ibs.versionedReads.access[addr] = accessOptions{}
}

func (u *GuillotineTxUndo) pushAccess(addr accounts.Address, slot accounts.StorageKey, jLen int32, kind uint8) {
	n := len(u.access)
	if n < cap(u.access) {
		u.access = u.access[:n+1]
		e := &u.access[n]
		e.addr = addr
		e.slot = slot
		e.jLen = jLen
		e.kind = kind
		return
	}
	u.access = append(u.access, GuillotineAccessUndo{addr: addr, slot: slot, jLen: jLen, kind: kind})
}

func (u *GuillotineTxUndo) pushState(addr accounts.Address, key accounts.StorageKey, prev uint256.Int, aux uint64, jLen int32, kind uint8) {
	n := len(u.state)
	if n < cap(u.state) {
		u.state = u.state[:n+1]
		e := &u.state[n]
		e.addr = addr
		e.key = key
		e.prev = prev
		e.aux = aux
		e.jLen = jLen
		e.kind = kind
		return
	}
	u.state = append(u.state, GuillotineStateUndo{addr: addr, key: key, prev: prev, aux: aux, jLen: jLen, kind: kind})
}

func (ibs *IntraBlockState) addAddressToAccessListUndo(addr accounts.Address, u *GuillotineTxUndo) (addrMod bool) {
	addrMod = ibs.accessList.AddAddress(addr)
	if addrMod {
		if u != nil {
			u.pushAccess(addr, accounts.NilKey, int32(len(ibs.journal.entries)), 0)
		} else {
			ibs.journal.accessListAddAccountChange(addr)
		}
	}
	return addrMod
}

func (ibs *IntraBlockState) addSlotToAccessListUndo(addr accounts.Address, slot accounts.StorageKey, u *GuillotineTxUndo) (addrMod, slotMod bool) {
	addrMod, slotMod = ibs.accessList.AddSlot(addr, slot)
	if addrMod {
		if u != nil {
			u.pushAccess(addr, accounts.NilKey, int32(len(ibs.journal.entries)), 0)
		} else {
			ibs.journal.accessListAddAccountChange(addr)
		}
	}
	if slotMod {
		if u != nil {
			u.pushAccess(addr, slot, int32(len(ibs.journal.entries)), 1)
		} else {
			ibs.journal.accessListAddSlotChange(addr, slot)
		}
	}
	return addrMod, slotMod
}

// GuillotineAddAddressToAccessList adds addr to the access list, recording the
// reversible undo entry into u when non-nil or ibs.journal otherwise.
func (ibs *IntraBlockState) GuillotineAddAddressToAccessList(addr accounts.Address, u *GuillotineTxUndo) bool {
	return ibs.addAddressToAccessListUndo(addr, u)
}

// GuillotineAddSlotToAccessList adds (addr, slot) to the access list, recording
// reversible undo entries into u when non-nil or ibs.journal otherwise.
func (ibs *IntraBlockState) GuillotineAddSlotToAccessList(addr accounts.Address, slot accounts.StorageKey, u *GuillotineTxUndo) (bool, bool) {
	return ibs.addSlotToAccessListUndo(addr, slot, u)
}

// GuillotineAllocLog allocates a log entry from ibs.logs, recording the
// reversible undo entry into u when non-nil or ibs.journal otherwise.
func (ibs *IntraBlockState) GuillotineAllocLog(addr common.Address, numTopics, dataSize int, u *GuillotineTxUndo) *types.Log {
	if u == nil {
		return ibs.AllocLog(addr, numTopics, dataSize)
	}
	txIndex := ibs.txIndex
	u.pushState(accounts.NilAddress, accounts.NilKey, uint256.Int{}, uint64(txIndex), int32(len(ibs.journal.entries)), guillotineUndoLog)
	a := &ibs.logs
	logIdx := len(a.entries)
	entries := slices.Grow(a.entries, 1)[:logIdx+1]
	a.entries = entries

	lp := a.take()
	entries[logIdx] = lp
	lp.Address = addr
	lp.Topics = slices.Grow(lp.Topics[:0], numTopics)[:numTopics]
	lp.Data = slices.Grow(lp.Data[:0], dataSize)[:dataSize]
	lp.Removed = false
	lp.TxHash, lp.BlockHash = common.Hash{}, common.Hash{}
	lp.TxIndex = hexutil.Uint(txIndex)
	lp.BlockNumber = 0
	lp.Index = hexutil.Uint(a.indexInBlock)
	a.indexInBlock++
	return lp
}

// GuillotineRootResolveCode resolves contract code on serial root CALL in a
// single stateObjects lookup when non-delegated non-empty code is already
// resident in RAM, returning the cached GuillotineAccount handle for reuse.
func (ibs *IntraBlockState) GuillotineRootResolveCode(addr accounts.Address) (accounts.Code, GuillotineAccount, error) {
	if ibs.versionMap == nil && ibs.codeAccess == nil {
		if so := ibs.stateObjects[addr]; so != nil && !so.deleted && so.code.Bytes != nil {
			n := len(so.code.Bytes)
			if n > 0 && n != 23 {
				return so.code, GuillotineAccount{so: so}, nil
			}
		}
	}
	code, err := ibs.ResolveCode(addr)
	return code, GuillotineAccount{}, err
}

func (ibs *IntraBlockState) resolveSerialAcct(addr accounts.Address, acct GuillotineAccount) (*stateObject, error) {
	if so := acct.so; so != nil && !so.deleted && so.db == ibs && so.address == addr {
		return so, nil
	}
	if so := ibs.stateObjects[addr]; so != nil {
		return so, nil
	}
	return ibs.getStateObject(addr, true)
}

// GuillotineReadSlot warms the slot in the access list and returns committed
// original and current storage values using a single state-object lookup on
// serial blocks while preserving full versioned OCC reads when versionMap != nil.
func (ibs *IntraBlockState) GuillotineReadSlot(addr accounts.Address, key accounts.StorageKey) (orig, cur [32]byte, warm, ok bool) {
	return ibs.GuillotineReadSlotAcct(addr, key, GuillotineAccount{}, nil)
}

// GuillotineReadSlotAcct is identical to GuillotineReadSlot, reusing a cached
// serial-mode GuillotineAccount handle when valid, probing originStorage /
// dirtyStorage directly, and recording access-list undo into u when active.
func (ibs *IntraBlockState) GuillotineReadSlotAcct(addr accounts.Address, key accounts.StorageKey, acct GuillotineAccount, u *GuillotineTxUndo) (orig, cur [32]byte, warm, ok bool) {
	if ibs.SlotKnownWarm(addr, key) {
		warm = true
	} else {
		_, added := ibs.addSlotToAccessListUndo(addr, key, u)
		warm = !added
	}
	if ibs.versionMap == nil {
		so, err := ibs.resolveSerialAcct(addr, acct)
		if err != nil {
			return orig, cur, warm, false
		}
		if so == nil || so.deleted {
			return orig, cur, warm, true
		}
		if so.fakeStorage != nil {
			fv := so.fakeStorage[key]
			var v [32]byte
			if !fv.IsZero() {
				v = fv.Bytes32()
			}
			return v, v, warm, true
		}
		var origVal uint256.Int
		var cached bool
		if len(so.originStorage) > 0 {
			origVal, cached = so.originStorage[key]
		}
		if !cached {
			if !so.createdContract || dbg.TraceTransactionIO {
				origVal, err = so.GetCommittedState(key)
				if err != nil {
					return orig, cur, warm, false
				}
			}
		}
		if !origVal.IsZero() {
			orig = origVal.Bytes32()
		}
		if len(so.dirtyStorage) > 0 {
			if curVal, dirty := so.dirtyStorage[key]; dirty {
				if !curVal.IsZero() {
					cur = curVal.Bytes32()
				}
				return orig, cur, warm, true
			}
		}
		return orig, orig, warm, true
	}
	current, err := ibs.GetState(addr, key)
	if err != nil {
		return orig, cur, warm, false
	}
	original, err := ibs.GetCommittedState(addr, key)
	if err != nil {
		return orig, cur, warm, false
	}
	return original.Bytes32(), current.Bytes32(), warm, true
}

// GuillotinePublish verifies expected storage values and applies a writeback
// batch using a single state-object lookup on serial blocks while preserving
// full versioned OCC writes when versionMap != nil.
func (ibs *IntraBlockState) GuillotinePublish(addr accounts.Address, changes []GuillotineChange) bool {
	return ibs.GuillotinePublishAcct(addr, changes, nil, GuillotineAccount{}, false, nil)
}

// GuillotinePublishHint is identical to GuillotinePublish, reusing a cached
// interned StorageKey when a change key matches hintWord.
func (ibs *IntraBlockState) GuillotinePublishHint(addr accounts.Address, changes []GuillotineChange, hintWord [32]byte, hintKey accounts.StorageKey, hasHint bool) bool {
	var keysBuf [8]accounts.StorageKey
	var keys []accounts.StorageKey
	if hasHint && len(changes) <= len(keysBuf) {
		for i := range changes {
			if changes[i].Key == hintWord {
				keysBuf[i] = hintKey
			}
		}
		keys = keysBuf[:len(changes)]
	}
	return ibs.GuillotinePublishAcct(addr, changes, keys, GuillotineAccount{}, false, nil)
}

// GuillotinePublishAcct verifies expected storage values and applies a
// writeback batch, reusing pre-interned keys (optional), a cached serial-mode
// GuillotineAccount handle, frame-certified non-revertable address access, and
// call-scoped reversible undo logging when u != nil.
func (ibs *IntraBlockState) GuillotinePublishAcct(addr accounts.Address, changes []GuillotineChange, keys []accounts.StorageKey, acct GuillotineAccount, addrMarkedNonRev bool, u *GuillotineTxUndo) bool {
	if ibs.versionMap != nil {
		for i := range changes {
			r := &changes[i]
			var k accounts.StorageKey
			if i < len(keys) && keys[i] != accounts.NilKey {
				k = keys[i]
			} else {
				k = accounts.InternKey(r.Key)
			}
			cur, err := ibs.GetState(addr, k)
			if err != nil || cur.Bytes32() != r.Expected {
				return false
			}
			var next uint256.Int
			next.SetBytes32(r.Value[:])
			if err = ibs.SetState(addr, k, next); err != nil {
				return false
			}
		}
		return true
	}
	so, err := ibs.resolveSerialAcct(addr, acct)
	if err != nil {
		return false
	}
	if so != nil && !so.deleted && so.fakeStorage == nil && ibs.tracingHooks == nil {
		wroteCount := 0
		for i := range changes {
			r := &changes[i]
			var k accounts.StorageKey
			if i < len(keys) && keys[i] != accounts.NilKey {
				k = keys[i]
			} else {
				k = accounts.InternKey(r.Key)
			}
			var (
				prev  uint256.Int
				clean bool
			)
			if len(so.dirtyStorage) > 0 {
				if v, dirty := so.dirtyStorage[k]; dirty {
					prev = v
					goto havePrev
				}
			}
			clean = true
			if len(so.originStorage) > 0 {
				if v, cached := so.originStorage[k]; cached {
					prev = v
					goto havePrev
				}
			}
			if !so.createdContract || dbg.TraceTransactionIO {
				prev, err = so.GetCommittedState(k)
				if err != nil {
					goto fail
				}
			}
		havePrev:
			if prev.IsZero() {
				if r.Expected != ([32]byte{}) {
					goto fail
				}
			} else if prev.Bytes32() != r.Expected {
				goto fail
			}
			var next uint256.Int
			if r.Value != ([32]byte{}) {
				next.SetBytes32(r.Value[:])
			}
			if prev == next {
				continue
			}
			if u != nil {
				u.pushState(so.address, k, prev, 0, int32(len(ibs.journal.entries)), guillotineUndoStorage)
			} else {
				ibs.journal.storageChange(so.address, k, prev, clean)
			}
			if so.dirtyStorage == nil {
				so.dirtyStorage = make(Storage)
			}
			so.dirtyStorage[k] = next
			wroteCount++
		}
		if wroteCount > 0 {
			if u != nil {
				ibs.journal.dirties[so.address] += wroteCount
			}
			if !addrMarkedNonRev {
				ibs.MarkAddressAccess(addr, true)
			}
		}
		return true
	fail:
		if wroteCount > 0 && u != nil {
			ibs.journal.dirties[so.address] += wroteCount
		}
		return false
	}
	wrote := false
	for i := range changes {
		r := &changes[i]
		var k accounts.StorageKey
		if i < len(keys) && keys[i] != accounts.NilKey {
			k = keys[i]
		} else {
			k = accounts.InternKey(r.Key)
		}
		if so == nil || so.deleted {
			if r.Expected != ([32]byte{}) {
				return false
			}
			if r.Value == ([32]byte{}) {
				continue
			}
			so = ibs.createObject(addr, so)
		}
		if so.fakeStorage != nil {
			prev := so.fakeStorage[k]
			if prev.Bytes32() != r.Expected {
				return false
			}
			var next uint256.Int
			next.SetBytes32(r.Value[:])
			ibs.journal.fakeStorageChange(so.address, k, prev)
			so.fakeStorage[k] = next
			wrote = true
			continue
		}
		var (
			prev  uint256.Int
			clean bool
		)
		if v, dirty := so.dirtyStorage[k]; dirty {
			prev = v
		} else {
			clean = true
			if v, cached := so.originStorage[k]; cached {
				prev = v
			} else if !so.createdContract || dbg.TraceTransactionIO {
				prev, err = so.GetCommittedState(k)
				if err != nil {
					return false
				}
			}
		}
		if prev.IsZero() {
			if r.Expected != ([32]byte{}) {
				return false
			}
		} else if prev.Bytes32() != r.Expected {
			return false
		}
		var next uint256.Int
		if r.Value != ([32]byte{}) {
			next.SetBytes32(r.Value[:])
		}
		if prev == next {
			continue
		}
		if u != nil {
			u.pushState(so.address, k, prev, 0, int32(len(ibs.journal.entries)), guillotineUndoStorage)
			ibs.journal.dirties[so.address]++
		} else {
			ibs.journal.storageChange(so.address, k, prev, clean)
		}
		if ibs.tracingHooks != nil && ibs.tracingHooks.OnStorageChange != nil {
			ibs.tracingHooks.OnStorageChange(so.address, k, prev, next)
		}
		if so.dirtyStorage == nil {
			so.dirtyStorage = make(Storage)
		}
		so.dirtyStorage[k] = next
		wrote = true
	}
	if wrote && !addrMarkedNonRev {
		ibs.MarkAddressAccess(addr, true)
	}
	return true
}

// GuillotineJournalMark captures the current journal and revision-stack lengths
// without mutating revisions on the normal non-panicking path.
func (ibs *IntraBlockState) GuillotineJournalMark() (int, int) {
	return ibs.journal.length(), len(ibs.revisions.valid)
}

// GuillotineRevertMark rolls back all journal entries and revisions appended
// after a mark captured by GuillotineJournalMark.
func (ibs *IntraBlockState) GuillotineRevertMark(journalLen, revLen int) {
	ibs.revisions.valid = ibs.revisions.valid[:revLen]
	ibs.journal.revert(ibs, journalLen)
}

// GuillotineIsVersioned reports whether OCC versioned state is active.
func (ibs *IntraBlockState) GuillotineIsVersioned() bool {
	return ibs.versionMap != nil
}

// GuillotineWarmWithCodeHint warms addr in the access list and returns a
// side-effect-free RAM-only code size (plus 23-byte EIP-7702 prefix when
// len==23) if already resident on serial execution without touching disk,
// OCC versionMap, or codeAccess hooks.
func (ibs *IntraBlockState) GuillotineWarmWithCodeHint(addr accounts.Address, u *GuillotineTxUndo) (warm bool, codeSize int, code23 [23]byte, hintState uint8) {
	warm = !ibs.addAddressToAccessListUndo(addr, u)
	if ibs.versionMap != nil || ibs.codeAccess != nil {
		return warm, 0, code23, 0
	}
	if so := ibs.stateObjects[addr]; so != nil && !so.deleted {
		if so.code.Bytes != nil {
			codeSize = so.code.Len()
			if codeSize == 23 {
				copy(code23[:], so.code.Bytes)
				return warm, 23, code23, 2
			}
			return warm, codeSize, code23, 1
		}
		if so.data.CodeHash.IsEmpty() {
			return warm, 0, code23, 1
		}
	}
	return warm, 0, code23, 0
}

// GuillotineDirectCallCode resolves non-delegated, non-empty cached contract
// code and marks read access in a single state-object lookup on serial blocks.
// Returns ok=false for absent, deleted, empty, 23-byte EIP-7702, versioned,
// or uncached code so the caller falls back to full ResolveCode/Exist/Transfer.
func (ibs *IntraBlockState) GuillotineDirectCallCode(addr accounts.Address) (accounts.Code, GuillotineAccount, bool) {
	if ibs.versionMap != nil || ibs.codeAccess != nil {
		return accounts.Code{}, GuillotineAccount{}, false
	}
	so := ibs.stateObjects[addr]
	if so == nil || so.deleted || so.code.Bytes == nil {
		return accounts.Code{}, GuillotineAccount{}, false
	}
	n := len(so.code.Bytes)
	if n == 0 || n == 23 || so.data.Empty() {
		return accounts.Code{}, GuillotineAccount{}, false
	}
	ibs.GuillotineMarkNonRevAccess(addr)
	return so.code, GuillotineAccount{so: so}, true
}

// GuillotineWarmAndDirectCall warms addr in the access list and, on serial
// execution when non-delegated non-empty cached code is resident in RAM,
// returns the code and cached GuillotineAccount in a single stateObjects lookup.
func (ibs *IntraBlockState) GuillotineWarmAndDirectCall(addr accounts.Address, u *GuillotineTxUndo) (warm bool, code accounts.Code, acct GuillotineAccount, fastOK bool, codeSize int, code23 [23]byte, hintState uint8) {
	warm = !ibs.addAddressToAccessListUndo(addr, u)
	if ibs.versionMap != nil || ibs.codeAccess != nil {
		return warm, code, acct, false, 0, code23, 0
	}
	so := ibs.stateObjects[addr]
	if so == nil || so.deleted {
		return warm, code, acct, false, 0, code23, 0
	}
	if so.code.Bytes != nil {
		n := len(so.code.Bytes)
		if n == 23 {
			copy(code23[:], so.code.Bytes)
			return warm, code, acct, false, 23, code23, 2
		}
		if n > 0 && !so.data.Empty() {
			return warm, so.code, GuillotineAccount{so: so}, true, n, code23, 1
		}
		return warm, code, acct, false, n, code23, 1
	}
	if so.data.CodeHash.IsEmpty() {
		return warm, code, acct, false, 0, code23, 1
	}
	return warm, code, acct, false, 0, code23, 0
}

// GuillotineDirectCreateCaller checks caller nonce and balance in a single
// stateObjects lookup (or via cached callerAcct) on serial blocks for direct
// C-stack CREATE/CREATE2.
func (ibs *IntraBlockState) GuillotineDirectCreateCaller(caller accounts.Address, callerAcct GuillotineAccount, val uint256.Int) (nonce uint64, resolvedAcct GuillotineAccount, balOK, fast bool) {
	if ibs.versionMap != nil || ibs.noMaterialize || ibs.tracingHooks != nil {
		return 0, GuillotineAccount{}, false, false
	}
	so := callerAcct.so
	if so == nil || so.deleted || so.db != ibs || so.address != caller {
		so = ibs.stateObjects[caller]
	}
	if so == nil || so.deleted {
		return 0, GuillotineAccount{}, false, false
	}
	nonce = so.data.Nonce
	if nonce+1 < nonce {
		return nonce, GuillotineAccount{so: so}, false, true
	}
	if !val.IsZero() && so.data.Balance.Lt(&val) {
		return nonce, GuillotineAccount{so: so}, false, true
	}
	return nonce, GuillotineAccount{so: so}, true, true
}

// GuillotineDirectCreateSetup increments caller nonce, warms contractAddr,
// checks for creation collision, captures the journal/undo marks, and
// initializes the new contract stateObject in a single contract lookup on
// serial blocks. status: 1=ready, 4=collision.
func (ibs *IntraBlockState) GuillotineDirectCreateSetup(caller accounts.Address, callerAcct GuillotineAccount, callerMarkedNonRev bool, nonce uint64, contractAddr accounts.Address, val uint256.Int, systemCaller bool, u *GuillotineTxUndo) (jLen, revLen, uAcc, uState int, status uint8, needTransfer bool, newAcct GuillotineAccount, err error) {
	callerSO := callerAcct.so
	if callerSO == nil || callerSO.deleted || callerSO.db != ibs || callerSO.address != caller {
		callerSO = ibs.stateObjects[caller]
	}
	if u != nil {
		u.pushState(caller, accounts.NilKey, uint256.Int{}, callerSO.data.Nonce, int32(len(ibs.journal.entries)), guillotineUndoNonce)
		ibs.journal.dirties[caller]++
		callerSO.setNonce(nonce + 1)
	} else {
		callerSO.SetNonce(nonce+1, true, tracing.NonceChangeContractCreator)
	}
	if !callerMarkedNonRev {
		ibs.MarkAddressAccess(caller, true)
	}
	ibs.addAddressToAccessListUndo(contractAddr, u)
	ibs.GuillotineMarkNonRevAccess(contractAddr)

	var previous *stateObject
	if ibs.versionMap == nil && !ibs.noMaterialize && !dbg.TraceDomainIO && !dbg.TraceTransactionIO && !dbg.KVReadLevelledMetrics {
		previous = ibs.stateObjects[contractAddr]
		if previous == nil {
			if bi, ok := ibs.balanceInc[contractAddr]; ok && !bi.transferred {
				previous, err = ibs.getStateObject(contractAddr, true)
				if err != nil {
					return 0, 0, 0, 0, 0, false, GuillotineAccount{}, err
				}
			} else if _, knownNil := ibs.nilAccounts[contractAddr]; !knownNil {
				readAccount, rErr := ibs.stateReader.ReadAccountData(contractAddr)
				ibs.recordStateReadError(rErr)
				if rErr != nil {
					return 0, 0, 0, 0, 0, false, GuillotineAccount{}, rErr
				}
				if readAccount != nil {
					previous = newObject(ibs, contractAddr, readAccount, readAccount)
					ibs.setStateObject(contractAddr, previous)
				}
			}
		}
	} else {
		previous, err = ibs.getStateObject(contractAddr, true)
		if err != nil {
			return 0, 0, 0, 0, 0, false, GuillotineAccount{}, err
		}
	}
	if previous != nil && !previous.deleted && (previous.data.Nonce != 0 || !previous.data.CodeHash.IsEmpty()) {
		return 0, 0, 0, 0, 4, false, GuillotineAccount{}, nil
	}
	jLen, revLen = ibs.GuillotineJournalMark()
	if u != nil {
		uAcc, uState = u.Marks()
	}
	if previous == nil {
		var newObj *stateObject
		if u != nil {
			var account, original accounts.Account
			account.Root = empty.RootHash
			newObj = newObject(ibs, contractAddr, &account, &original)
			newObj.setNonce(0)
			u.pushState(contractAddr, accounts.NilKey, uint256.Int{}, 0, int32(len(ibs.journal.entries)), guillotineUndoCreateObject)
			newObj.newlyCreated = true
			ibs.setStateObject(contractAddr, newObj)
			newObj.createdContract = true
			newObj.data.Incarnation = 1
			u.pushState(contractAddr, accounts.NilKey, uint256.Int{}, 0, int32(len(ibs.journal.entries)), guillotineUndoNonce)
			ibs.journal.dirties[contractAddr] += 2
			newObj.setNonce(1)
		} else {
			newObj = ibs.createObject(contractAddr, nil)
			newObj.createdContract = true
			newObj.data.Incarnation = 1
			newObj.SetNonce(1, true, tracing.NonceChangeNewContract)
		}
		return jLen, revLen, uAcc, uState, 1, !val.IsZero() || systemCaller, GuillotineAccount{so: newObj}, nil
	}
	if err = ibs.CreateAccount(contractAddr, true); err != nil {
		if u != nil {
			ibs.GuillotineRevertUndo(u, jLen, revLen, uAcc, uState)
		} else {
			ibs.GuillotineRevertMark(jLen, revLen)
		}
		return 0, 0, 0, 0, 0, false, GuillotineAccount{}, err
	}
	if err = ibs.SetNonce(contractAddr, 1, tracing.NonceChangeNewContract); err != nil {
		if u != nil {
			ibs.GuillotineRevertUndo(u, jLen, revLen, uAcc, uState)
		} else {
			ibs.GuillotineRevertMark(jLen, revLen)
		}
		return 0, 0, 0, 0, 0, false, GuillotineAccount{}, err
	}
	return jLen, revLen, uAcc, uState, 1, true, GuillotineAccount{}, nil
}

// GuillotineFinishCreateLastCode fast-commits deployed code when it matches
// ibs.lastCode (reusing immutable bytes and pre-interned CodeHash without
// allocation or Keccak) on serial non-traced fresh creations.
func (ibs *IntraBlockState) GuillotineFinishCreateLastCode(addr accounts.Address, acct GuillotineAccount, code []byte, u *GuillotineTxUndo) bool {
	if len(code) == 0 || ibs.versionMap != nil || ibs.noMaterialize || ibs.tracingHooks != nil || dbg.TraceTransactionIO {
		return false
	}
	canonical := ibs.lastCode
	if len(canonical.Bytes) != len(code) || !bytes.Equal(code, canonical.Bytes) {
		return false
	}
	so := acct.so
	if so == nil || so.deleted || so.db != ibs || so.address != addr || so.code.Bytes != nil || !so.data.CodeHash.IsEmpty() {
		return false
	}
	if u != nil {
		u.pushState(addr, accounts.NilKey, uint256.Int{}, 0, int32(len(ibs.journal.entries)), guillotineUndoEmptyCode)
		ibs.journal.dirties[addr]++
	} else {
		ibs.journal.codeChange(addr, nil, so.data.CodeHash, true)
	}
	so.setCode(canonical)
	return true
}

// GuillotineFinishCreateCode installs newly deployed contract code on a
// direct-created account using a pre-constructed accounts.Code and cached
// stateObject handle when valid, falling back to ibs.SetCode otherwise.
func (ibs *IntraBlockState) GuillotineFinishCreateCode(addr accounts.Address, acct GuillotineAccount, canonical accounts.Code, u *GuillotineTxUndo) error {
	if len(canonical.Bytes) == 0 {
		return ibs.SetCode(addr, nil, tracing.CodeChangeContractCreation)
	}
	if ibs.versionMap == nil && !ibs.noMaterialize && ibs.tracingHooks == nil && !dbg.TraceTransactionIO {
		if so := acct.so; so != nil && !so.deleted && so.db == ibs && so.address == addr && so.code.Bytes == nil && so.data.CodeHash.IsEmpty() {
			ibs.lastCode = canonical
			if u != nil {
				u.pushState(addr, accounts.NilKey, uint256.Int{}, 0, int32(len(ibs.journal.entries)), guillotineUndoEmptyCode)
				ibs.journal.dirties[addr]++
			} else {
				ibs.journal.codeChange(addr, nil, so.data.CodeHash, true)
			}
			so.setCode(canonical)
			return nil
		}
	}
	return ibs.SetCode(addr, canonical.Bytes, tracing.CodeChangeContractCreation)
}
