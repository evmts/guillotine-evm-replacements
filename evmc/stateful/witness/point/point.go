package vm

/*
#cgo linux LDFLAGS: -ldl -pthread
#include "point.h"
*/
import "C"

import (
	"fmt"
	"unsafe"

	"github.com/ethereum/go-ethereum/crypto/kzg4844"
)

// WitnessPointReport reconciles all point checks after the last witness.
func WitnessPointReport() { C.witness_point_report() }

func witnessVerifyPoint(c kzg4844.Commitment, z kzg4844.Point, y kzg4844.Claim, p kzg4844.Proof) error {
	req := C.witness_point_query((*C.uchar)(unsafe.Pointer(&c[0])), (*C.uchar)(unsafe.Pointer(&z[0])),
		(*C.uchar)(unsafe.Pointer(&y[0])), (*C.uchar)(unsafe.Pointer(&p[0])))
	var err error
	if req == -1 || req >= 2 {
		err = kzg4844.VerifyProof(c, z, y, p)
	} else if req == 0 {
		err = fmt.Errorf("point proof rejected")
	}
	var ok C.int
	if err == nil {
		ok = 1
	}
	C.witness_point_record(req, ok)
	return err
}
