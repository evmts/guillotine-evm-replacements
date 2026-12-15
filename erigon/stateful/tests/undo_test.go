package state

import "testing"

func TestGuillotineUndoRelease(t *testing.T) {
	for _, revert := range []bool{false, true} {
		var u GuillotineTxUndo
		u.Init()
		for i := 0; i < 150; i++ {
			u.access = append(u.access, GuillotineAccessUndo{jLen: 1})
			u.state = append(u.state, GuillotineStateUndo{jLen: 1})
		}
		if revert {
			// Mirror the truncation after undoing a reverted root.
			clear(u.access)
			clear(u.state)
			u.access = u.access[:0]
			u.state = u.state[:0]
		}
		u.Clear()
		if len(u.access) != 0 || len(u.state) != 0 || cap(u.access) != len(u.accessBuf) || cap(u.state) != len(u.stateBuf) {
			t.Errorf("revert %v retained overflow buffers", revert)
		}
		for _, x := range u.accessBuf {
			if x.jLen != 0 {
				t.Errorf("revert %v retained inline access entries", revert)
				break
			}
		}
		for _, x := range u.stateBuf {
			if x.jLen != 0 {
				t.Errorf("revert %v retained inline state entries", revert)
				break
			}
		}
	}
}
