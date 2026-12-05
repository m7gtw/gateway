//go:build wasip1

package m7gtw

import (
	"encoding/json"
	"errors"
	"fmt"
	"unsafe"
)

//go:wasmimport m7gtw input_len
func inputLen() int32

//go:wasmimport m7gtw input_read
func inputRead(ptr unsafe.Pointer, size int32) int32

//go:wasmimport m7gtw output_write
func outputWrite(ptr unsafe.Pointer, size int32) int32

//go:wasmimport m7gtw result_read
func resultRead(ptr unsafe.Pointer, size int32) int32

// Input returns this call's input.
func Input() []byte {
	n := inputLen()
	if n <= 0 {
		return nil
	}
	buf := make([]byte, n)
	inputRead(unsafe.Pointer(&buf[0]), n)
	return buf
}

// ErrOutputLimit means the output passed the plugin's limit; the call ends.
var ErrOutputLimit = errors.New("output limit reached")

// Output appends b to the call's output.
func Output(b []byte) error {
	if len(b) == 0 {
		return nil
	}
	if outputWrite(unsafe.Pointer(&b[0]), int32(len(b))) != 0 {
		return ErrOutputLimit
	}
	return nil
}

func readResult(n int32) []byte {
	if n <= 0 {
		return nil
	}
	buf := make([]byte, n)
	resultRead(unsafe.Pointer(&buf[0]), n)
	return buf
}

// RunGuardrail decodes the guardrail input, calls fn and writes its verdict.
// A malformed input is answered with deny, so a broken call fails closed.
func RunGuardrail(fn func(GuardrailRequest) GuardrailVerdict) {
	var req GuardrailRequest
	verdict := GuardrailVerdict{Action: Deny, Reason: "invalid_input"}
	if json.Unmarshal(Input(), &req) == nil {
		verdict = fn(req)
	}
	out, _ := json.Marshal(verdict)
	_ = Output(out)
}

// HTTPError is a refusal or failure of HTTPCall.
type HTTPError struct{ Code int32 }

func (e HTTPError) Error() string {
	switch e.Code {
	case -2:
		return "destination or secret not allowed"
	case -3:
		return "http call budget exhausted"
	case -4:
		return "invalid http request"
	case -6:
		return "response too large"
	case -7:
		return "http_call not granted"
	}
	return fmt.Sprintf("http call failed (%d)", e.Code)
}
