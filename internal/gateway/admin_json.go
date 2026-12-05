package gateway

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"unicode/utf8"
)

// Shared by prompt revisions and usage taxonomy; profiles keep their own typed validation.
func adminJSONResponse(w http.ResponseWriter, value any) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "private, no-store")
	_ = json.NewEncoder(w).Encode(value)
}

func readAdminJSONObject(w http.ResponseWriter, r *http.Request, maxBytes int64) ([]byte, bool) {
	return readAdminJSONObjectDepth(w, r, maxBytes, 12)
}
func readAdminJSONObjectDepth(w http.ResponseWriter, r *http.Request, maxBytes int64, maxDepth int) ([]byte, bool) {
	r.Body = http.MaxBytesReader(w, r.Body, maxBytes)
	raw, err := io.ReadAll(r.Body)
	if err != nil {
		problem(w, 413, "request_too_large", "JSON exceeds the request size limit")
		return nil, false
	}
	if !utf8.Valid(raw) {
		problem(w, 400, "invalid_request", "JSON must contain valid UTF-8")
		return nil, false
	}
	var object map[string]json.RawMessage
	if json.Unmarshal(raw, &object) != nil || object == nil {
		problem(w, 400, "invalid_request", "A single JSON object is required")
		return nil, false
	}
	d := json.NewDecoder(bytes.NewReader(raw))
	d.UseNumber()
	remaining := 20000
	if checkAdminJSONDepth(d, 0, &remaining, maxDepth) != nil {
		problem(w, 400, "invalid_request", "JSON must have unique keys and bounded nesting")
		return nil, false
	}
	if _, err = d.Token(); err != io.EOF {
		problem(w, 400, "invalid_request", "A single JSON object is required")
		return nil, false
	}
	return raw, true
}
func decodeAdminJSONBytes(w http.ResponseWriter, raw []byte, out any) bool {
	d := json.NewDecoder(bytes.NewReader(raw))
	d.DisallowUnknownFields()
	if d.Decode(out) != nil {
		problem(w, 400, "invalid_request", "Invalid JSON fields")
		return false
	}
	return true
}
func decodeAdminJSON(w http.ResponseWriter, r *http.Request, out any, maxBytes int64) bool {
	raw, ok := readAdminJSONObject(w, r, maxBytes)
	if !ok {
		return false
	}
	return decodeAdminJSONBytes(w, raw, out)
}

func checkAdminJSON(d *json.Decoder, depth int, remaining *int) error {
	return checkAdminJSONDepth(d, depth, remaining, 12)
}
func checkAdminJSONDepth(d *json.Decoder, depth int, remaining *int, maxDepth int) error {
	*remaining = *remaining - 1
	if depth > maxDepth || *remaining < 0 {
		return errors.New("JSON bounds")
	}
	token, err := d.Token()
	if err != nil {
		return err
	}
	delimiter, ok := token.(json.Delim)
	if !ok {
		return nil
	}
	switch delimiter {
	case '{':
		seen := map[string]bool{}
		for d.More() {
			key, err := d.Token()
			if err != nil {
				return err
			}
			name, ok := key.(string)
			if !ok || seen[name] {
				return errors.New("duplicate key")
			}
			seen[name] = true
			if err = checkAdminJSONDepth(d, depth+1, remaining, maxDepth); err != nil {
				return err
			}
		}
	case '[':
		for d.More() {
			if err = checkAdminJSONDepth(d, depth+1, remaining, maxDepth); err != nil {
				return err
			}
		}
	default:
		return errors.New("invalid delimiter")
	}
	_, err = d.Token()
	return err
}
