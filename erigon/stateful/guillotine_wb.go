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
	"github.com/erigontech/erigon/execution/types/accounts"
	"github.com/holiman/uint256"
)

// GuillotineChange mirrors stateful.Change for zero-copy batched writeback.
type GuillotineChange struct {
	Key, Expected, Value [32]byte
}

func (ibs *IntraBlockState) GuillotineObservesStorage() bool {
	t := ibs.tracingHooks
	return t != nil && (t.OnStorageChange != nil || t.OnBalanceChange != nil || t.OnNonceChange != nil || t.OnNonceChangeV2 != nil || t.OnCodeChange != nil || t.OnCodeChangeV2 != nil)
}

// GuillotineReadSlot warms the slot in the access list and returns committed
// original and current storage values using a single state-object lookup on
// serial blocks while preserving full versioned OCC reads when versionMap != nil.
func (ibs *IntraBlockState) GuillotineReadSlot(addr accounts.Address, key accounts.StorageKey) (orig, cur [32]byte, warm, ok bool) {
	if ibs.SlotKnownWarm(addr, key) {
		warm = true
	} else {
		_, added := ibs.AddSlotToAccessList(addr, key)
		warm = !added
	}
	if ibs.versionMap == nil {
		so, err := ibs.getStateObject(addr, true)
		if err != nil {
			return orig, cur, warm, false
		}
		if so == nil || so.deleted {
			return orig, cur, warm, true
		}
		if so.fakeStorage != nil {
			fv := so.fakeStorage[key]
			v := fv.Bytes32()
			return v, v, warm, true
		}
		origVal, err := so.GetCommittedState(key)
		if err != nil {
			return orig, cur, warm, false
		}
		if curVal, dirty := so.dirtyStorage[key]; dirty {
			return origVal.Bytes32(), curVal.Bytes32(), warm, true
		}
		o := origVal.Bytes32()
		return o, o, warm, true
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
	if ibs.versionMap != nil {
		for i := range changes {
			r := &changes[i]
			k := accounts.InternKey(r.Key)
			cur, err := ibs.GetState(addr, k)
			if err != nil || cur.Bytes32() != r.Expected {
				return false
			}
			var next uint256.Int
			next.SetBytes(r.Value[:])
			if err = ibs.SetState(addr, k, next); err != nil {
				return false
			}
		}
		return true
	}
	so, err := ibs.getStateObject(addr, true)
	if err != nil {
		return false
	}
	wrote := false
	for i := range changes {
		r := &changes[i]
		k := accounts.InternKey(r.Key)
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
			next.SetBytes(r.Value[:])
			ibs.journal.fakeStorageChange(so.address, k, prev)
			so.fakeStorage[k] = next
			wrote = true
			continue
		}
		prev, clean, err := so.GetState(k)
		if err != nil || prev.Bytes32() != r.Expected {
			return false
		}
		var next uint256.Int
		next.SetBytes(r.Value[:])
		if prev == next {
			continue
		}
		ibs.journal.storageChange(so.address, k, prev, clean)
		if ibs.tracingHooks != nil && ibs.tracingHooks.OnStorageChange != nil {
			ibs.tracingHooks.OnStorageChange(so.address, k, prev, next)
		}
		so.setState(k, next)
		wrote = true
	}
	if wrote {
		ibs.MarkAddressAccess(addr, true)
	}
	return true
}
