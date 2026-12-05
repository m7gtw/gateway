package extensions

import (
	"context"
	"encoding/json"
	"errors"
	"math"
	"net/http"
	"net/url"
	"slices"
	"strings"

	"github.com/tetratelabs/wazero"
	"github.com/tetratelabs/wazero/api"
)

// The "m7gtw" host module, ABI m7gtw-ext-v1. Every function works on the
// calling instance's own memory and the per-call state in its context:
//
//	input_len() -> i32                 bytes of this call's input
//	input_read(ptr, len) -> i32        copies the input; returns bytes copied
//	output_write(ptr, len) -> i32      appends to the output; past the limit
//	                                   the call ends with output_limit
//	result_read(ptr, len) -> i32       copies the last host result
//	http_call(ptr, len) -> i32         (granted only) sends one request;
//	                                   returns the response length to read
//	                                   with result_read, or a negative code
//
// Pointers that fall outside memory return -4 instead of trapping the host.
func instantiateHost(ctx context.Context, rt wazero.Runtime, granted []string) error {
	i32 := api.ValueTypeI32
	b := rt.NewHostModuleBuilder(hostModule)
	b.NewFunctionBuilder().WithGoModuleFunction(api.GoModuleFunc(func(ctx context.Context, _ api.Module, stack []uint64) {
		stack[0] = api.EncodeI32(int32(len(stateOf(ctx).input))) // #nosec G115 -- input is at most the MaxInputBytes ceiling, refused before the call
	}), nil, []api.ValueType{i32}).Export("input_len")
	b.NewFunctionBuilder().WithGoModuleFunction(api.GoModuleFunc(func(ctx context.Context, m api.Module, stack []uint64) {
		stack[0] = copyOut(m, stateOf(ctx).input, stack[0], stack[1])
	}), []api.ValueType{i32, i32}, []api.ValueType{i32}).Export("input_read")
	b.NewFunctionBuilder().WithGoModuleFunction(api.GoModuleFunc(func(ctx context.Context, m api.Module, stack []uint64) {
		s := stateOf(ctx)
		data, ok := m.Memory().Read(api.DecodeU32(stack[0]), api.DecodeU32(stack[1]))
		if !ok {
			stack[0] = api.EncodeI32(HTTPErrInvalid)
			return
		}
		if s.output.Len()+len(data) > s.maxOutput {
			// Cut: nothing past the limit is kept, and the call ends.
			s.cut = true
			_ = m.CloseWithExitCode(ctx, exitOutputLimit)
			stack[0] = api.EncodeI32(-1)
			return
		}
		s.output.Write(data)
		stack[0] = 0
	}), []api.ValueType{i32, i32}, []api.ValueType{i32}).Export("output_write")
	b.NewFunctionBuilder().WithGoModuleFunction(api.GoModuleFunc(func(ctx context.Context, m api.Module, stack []uint64) {
		stack[0] = copyOut(m, stateOf(ctx).result, stack[0], stack[1])
	}), []api.ValueType{i32, i32}, []api.ValueType{i32}).Export("result_read")
	if slices.Contains(granted, HostHTTPCall) {
		b.NewFunctionBuilder().WithGoModuleFunction(api.GoModuleFunc(func(ctx context.Context, m api.Module, stack []uint64) {
			stack[0] = api.EncodeI32(httpCall(ctx, m, api.DecodeU32(stack[0]), api.DecodeU32(stack[1])))
		}), []api.ValueType{i32, i32}, []api.ValueType{i32}).Export(HostHTTPCall)
	}
	_, err := b.Instantiate(ctx)
	return err
}

func copyOut(m api.Module, src []byte, ptr, size uint64) uint64 {
	n := min(len(src), int(api.DecodeU32(size)))
	if n == 0 {
		return 0
	}
	if !m.Memory().Write(api.DecodeU32(ptr), src[:n]) {
		return api.EncodeI32(HTTPErrInvalid)
	}
	return api.EncodeI32(int32(n)) // #nosec G115 -- n <= len(src): the input ceiling (16 MiB at most) or a result checked against MaxInt32
}

var httpMethods = []string{http.MethodGet, http.MethodPost, http.MethodPut, http.MethodPatch, http.MethodDelete}

// ValidHeaderName accepts an RFC 9110 token that is not a hop-by-hop or
// framing header the host owns.
func ValidHeaderName(name string) bool {
	if name == "" || len(name) > 64 {
		return false
	}
	for _, r := range name {
		if !(r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || strings.ContainsRune("!#$%&'*+-.^_`|~", r)) {
			return false
		}
	}
	switch strings.ToLower(name) {
	case "host", "content-length", "transfer-encoding", "connection", "upgrade", "te", "trailer", "proxy-authorization", "proxy-connection", "keep-alive", "expect", "cookie":
		return false
	}
	return true
}

func httpCall(ctx context.Context, m api.Module, ptr, size uint32) int32 {
	s := stateOf(ctx)
	s.result = nil
	// Grant and budget first, as before guest memory is read; sendHTTP
	// repeats them for the JavaScript bridge.
	if s.http == nil || s.maxHTTP <= 0 {
		s.httpDenied++
		return HTTPErrNotGranted
	}
	if s.httpCalls >= s.maxHTTP {
		return HTTPErrBudget
	}
	if size > maxHTTPRequestBytes {
		return HTTPErrInvalid
	}
	raw, ok := m.Memory().Read(ptr, size)
	if !ok {
		return HTTPErrInvalid
	}
	return s.sendHTTP(ctx, raw)
}

// sendHTTP validates and sends one http_call request for the call's team.
// It is shared by the WebAssembly host function and the JavaScript bridge,
// so both runtimes have exactly the same grant, budget and shape checks.
// On success the answer is in s.result and its length is returned.
func (s *callState) sendHTTP(ctx context.Context, raw []byte) int32 {
	s.result = nil
	if s.http == nil || s.maxHTTP <= 0 {
		s.httpDenied++
		return HTTPErrNotGranted
	}
	if s.httpCalls >= s.maxHTTP {
		return HTTPErrBudget
	}
	if len(raw) > maxHTTPRequestBytes {
		return HTTPErrInvalid
	}
	var req HTTPRequest
	dec := json.NewDecoder(strings.NewReader(string(raw)))
	dec.DisallowUnknownFields()
	if dec.Decode(&req) != nil || !slices.Contains(httpMethods, req.Method) || len(req.Headers) > maxHTTPHeaderEntries || len(req.Body) > 64<<10 {
		return HTTPErrInvalid
	}
	if u, err := url.Parse(req.URL); err != nil || u.User != nil || u.Fragment != "" || (u.Scheme != "https" && u.Scheme != "http") {
		return HTTPErrInvalid
	}
	for _, h := range req.Headers {
		if !ValidHeaderName(h.Name) || strings.ContainsAny(h.Value, "\r\n\x00") || len(h.Value) > 4096 || h.Secret != "" && !ValidSecretName(h.Secret) {
			return HTTPErrInvalid
		}
	}
	s.httpCalls++
	resp, err := s.http(ctx, req)
	switch {
	case errors.Is(err, ErrHTTPDenied):
		s.httpDenied++
		return HTTPErrDenied
	case errors.Is(err, ErrHTTPTooLarge):
		return HTTPErrTooLarge
	case err != nil:
		return HTTPErrUpstream
	}
	if len(resp.Body) > s.maxBody {
		return HTTPErrTooLarge
	}
	s.result, _ = json.Marshal(resp)
	if len(s.result) > math.MaxInt32 {
		s.result = nil
		return HTTPErrTooLarge
	}
	return int32(len(s.result)) // #nosec G115 -- at most MaxInt32, checked above
}
