package gateway

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"unicode/utf8"
)

// Reject ambiguous duplicate members before either JOSE or application claim
// parsing sees the JSON. Bounded parsing has no I/O or background goroutine.
func jwtJSONObject(raw []byte) (map[string]any, error) {
	return boundedJSONObject(raw, 12, 8192)
}

// quotaJSONObject reads a protected inference body with the same duplicate
// and number rules, sized for agents: tool schemas nest deeper than JWT
// claims, and a long conversation has many more members.
func quotaJSONObject(raw []byte) (map[string]any, error) {
	return boundedJSONObject(raw, 64, 1<<18)
}

func boundedJSONObject(raw []byte, maxDepth, nodes int) (map[string]any, error) {
	if !utf8.Valid(raw) {
		return nil, errJWTInvalid
	}
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.UseNumber()
	value, err := jwtJSONValue(decoder, maxDepth, &nodes)
	if err != nil {
		return nil, err
	}
	var extra any
	if decoder.Decode(&extra) != io.EOF {
		return nil, errJWTInvalid
	}
	object, ok := value.(map[string]any)
	if !ok {
		return nil, errJWTInvalid
	}
	return object, nil
}

// jwtJSONValue reads one value; depth is the nesting still allowed.
func jwtJSONValue(d *json.Decoder, depth int, nodes *int) (any, error) {
	*nodes--
	if depth < 0 || *nodes < 0 {
		return nil, errJWTInvalid
	}
	token, err := d.Token()
	if err != nil {
		return nil, errJWTInvalid
	}
	switch delimiter := token.(type) {
	case json.Delim:
		switch delimiter {
		case '{':
			object := map[string]any{}
			for d.More() {
				key, err := d.Token()
				if err != nil {
					return nil, errJWTInvalid
				}
				name, ok := key.(string)
				if !ok {
					return nil, errJWTInvalid
				}
				if _, exists := object[name]; exists {
					return nil, errJWTInvalid
				}
				value, err := jwtJSONValue(d, depth-1, nodes)
				if err != nil {
					return nil, err
				}
				object[name] = value
			}
			end, err := d.Token()
			if err != nil || end != json.Delim('}') {
				return nil, errJWTInvalid
			}
			return object, nil
		case '[':
			array := []any{}
			for d.More() {
				value, err := jwtJSONValue(d, depth-1, nodes)
				if err != nil {
					return nil, err
				}
				array = append(array, value)
			}
			end, err := d.Token()
			if err != nil || end != json.Delim(']') {
				return nil, errJWTInvalid
			}
			return array, nil
		default:
			return nil, errJWTInvalid
		}
	default:
		return token, nil
	}
}

var errJWTInvalid = errors.New("invalid inference access token")
var ErrJWTUnavailable = errors.New("inference JWT verification unavailable")
