package vm

import (
	"encoding/json"
	"os"
	"sync"
	"testing"

	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/crypto/kzg4844"
)

// Require the mode that runs both verifiers, including on invalid proofs.
func TestWitnessPointParity(t *testing.T) {
	if os.Getenv("GUILLOTINE_POINT_MODE") != "both" {
		t.Skip("requires both proof verifiers")
	}
	raw, err := os.ReadFile("testdata/precompiles/pointEvaluation.json")
	if err != nil {
		t.Fatal(err)
	}
	var cases []struct{ Input, Expected string }
	if err = json.Unmarshal(raw, &cases); err != nil || len(cases) == 0 {
		t.Fatal("missing point-evaluation cases")
	}
	pc := new(kzgPointEvaluation)
	for _, tc := range cases {
		b := common.FromHex(tc.Input)
		if len(b) != 192 {
			t.Fatal("bad vector length")
		}
		var wg sync.WaitGroup
		for range 8 {
			wg.Add(1)
			go func() {
				defer wg.Done()
				out, err := pc.Run(b)
				if err != nil || common.Bytes2Hex(out) != tc.Expected {
					t.Error("valid point rejected")
				}
			}()
		}
		wg.Wait()
		for _, index := range []int{0, 63, 95, 191} {
			changed := append([]byte(nil), b...)
			changed[index] ^= 1
			if _, err = pc.Run(changed); err == nil {
				t.Errorf("accepted change at %d", index)
			}
		}
		if _, err = pc.Run(b[:191]); err == nil {
			t.Error("short input accepted")
		}
	}
	// Exercise independent nonzero blobs using Geth's ordinary proving API.
	for i := byte(0); i < 5; i++ {
		var blob kzg4844.Blob
		blob[31], blob[2047] = i, i*3
		c, err := kzg4844.BlobToCommitment(&blob)
		if err != nil {
			t.Fatal(err)
		}
		var point kzg4844.Point
		point[31] = i
		proof, y, err := kzg4844.ComputeProof(&blob, point)
		if err != nil {
			t.Fatal(err)
		}
		if err = witnessVerifyPoint(c, point, y, proof); err != nil {
			t.Fatal(err)
		}
		y[31] ^= 1
		if err = witnessVerifyPoint(c, point, y, proof); err == nil {
			t.Error("accepted incorrect claim")
		}
	}
	WitnessPointReport()
}
