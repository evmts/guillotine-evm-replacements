// Copyright 2014 The go-ethereum Authors
// This file is part of the go-ethereum library.
//
// The go-ethereum library is free software: you can redistribute it and/or modify
// it under the terms of the GNU Lesser General Public License as published by
// the Free Software Foundation, either version 3 of the License, or
// (at your option) any later version.
//
// The go-ethereum library is distributed in the hope that it will be useful,
// but WITHOUT ANY WARRANTY; without even the implied warranty of
// MERCHANTABILITY or FITNESS FOR A PARTICULAR PURPOSE. See the
// GNU Lesser General Public License for more details.
//
// You should have received a copy of the GNU Lesser General Public License
// along with the go-ethereum library. If not, see <http://www.gnu.org/licenses/>.

package state

import "github.com/ethereum/go-ethereum/common"

// GuillotineStore performs the same state object, journal, and dirty write as
// SetState while returning both the previous and committed original values.
// A zero write to an absent account must never create that account.
func (s *StateDB) GuillotineStore(addr common.Address, k, v common.Hash) (common.Hash, common.Hash) {
	obj := s.getStateObject(addr)
	if obj == nil {
		if v == (common.Hash{}) {
			return common.Hash{}, common.Hash{}
		}
		obj = s.createObject(addr)
	}
	return obj.guillotineSetState(k, v)
}

func (s *stateObject) guillotineSetState(key, value common.Hash) (common.Hash, common.Hash) {
	// If the new value is the same as old, don't set. Otherwise, track only the
	// dirty changes, supporting reverting all of it back to no change.
	prev, origin := s.getState(key)
	if prev == value {
		return prev, origin
	}
	// New value is different, update and journal the change.
	s.db.journal.storageChange(s.address, key, prev, origin)
	s.setState(key, value, origin)
	return prev, origin
}

// GuillotineChange mirrors stateful.Change for zero-copy batched writeback.
type GuillotineChange struct {
	Key, Expected, Value common.Hash
}

// GuillotineWarmSlot warms the slot in the access list and returns true if the
// slot was already warm.
func (s *StateDB) GuillotineWarmSlot(addr common.Address, slot common.Hash) bool {
	addrMod, slotMod := s.accessList.AddSlot(addr, slot)
	if addrMod {
		// In practice, this should not happen, since there is no way to enter the
		// scope of 'address' without having the 'address' become already added
		// to the access list (via call-variant, create, etc).
		// Better safe than sorry, though.
		s.journal.accessListAddAccount(addr)
	}
	if slotMod {
		s.journal.accessListAddSlot(addr, slot)
	}
	return !slotMod
}

// GuillotineReadSlot warms the slot and returns committed original and current
// storage values in a single StateDB call.
func (s *StateDB) GuillotineReadSlot(addr common.Address, slot common.Hash) (orig, cur common.Hash, warm, ok bool) {
	warm = s.GuillotineWarmSlot(addr, slot)
	if obj := s.getStateObject(addr); obj != nil {
		cur, orig = obj.getState(slot)
	}
	return orig, cur, warm, s.Error() == nil
}

// GuillotinePublish verifies expected storage values and applies a writeback
// batch using a single state-object lookup for the contract address.
func (s *StateDB) GuillotinePublish(addr common.Address, changes []GuillotineChange) bool {
	obj := s.getStateObject(addr)
	for i := range changes {
		c := &changes[i]
		if obj == nil {
			if c.Expected != (common.Hash{}) {
				return false
			}
			if c.Value == (common.Hash{}) {
				continue
			}
			obj = s.createObject(addr)
		}
		prev, origin := obj.getState(c.Key)
		if prev != c.Expected {
			return false
		}
		if prev != c.Value {
			s.journal.storageChange(obj.address, c.Key, prev, origin)
			obj.setState(c.Key, c.Value, origin)
		}
		if s.Error() != nil {
			return false
		}
	}
	return true
}

// GuillotinePopSnapshot drops an unconsumed writeback recovery snapshot from
// the top of validRevisions when the frame completes normally.
func (s *StateDB) GuillotinePopSnapshot(revid int) {
	if n := len(s.journal.validRevisions); n > 0 && s.journal.validRevisions[n-1].id == revid {
		s.journal.validRevisions = s.journal.validRevisions[:n-1]
	}
}
