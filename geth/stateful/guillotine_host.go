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
