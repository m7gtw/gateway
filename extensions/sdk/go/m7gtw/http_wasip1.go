//go:build wasip1

package m7gtw

import (
	"encoding/json"
	"unsafe"
)

// http_call is declared in its own file: a plugin that never calls HTTPCall
// does not import it, so it loads without the http_call grant.
//
//go:wasmimport m7gtw http_call
func httpCall(ptr unsafe.Pointer, size int32) int32

// HTTPCall sends one request through the gateway. The gateway checks the
// destination against the team's allowlist and resolves secret references;
// the plugin itself has no network access.
func HTTPCall(req HTTPRequest) (HTTPResponse, error) {
	raw, err := json.Marshal(req)
	if err != nil {
		return HTTPResponse{}, err
	}
	n := httpCall(unsafe.Pointer(&raw[0]), int32(len(raw)))
	if n < 0 {
		return HTTPResponse{}, HTTPError{Code: n}
	}
	var resp HTTPResponse
	err = json.Unmarshal(readResult(n), &resp)
	return resp, err
}
