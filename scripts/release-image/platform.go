package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"regexp"
	"strconv"
	"strings"
	"unicode/utf16"
)

// Preserve the JSON representation of the reviewed platform archive. The
// historical encoder retained object order, decoded string escapes, emitted
// ASCII (including surrogate pairs) and normalized numbers in extension
// fields. Changing these bytes would change the scanned platform tar digest.
var scalar = regexp.MustCompile(`"(?:[^"\\]|\\.)*"|-?(?:0|[1-9][0-9]*)(?:\.[0-9]+)?(?:[eE][+-]?[0-9]+)?`)

func platformJSON(raw json.RawMessage) ([]byte, error) {
	var compact bytes.Buffer
	if err := json.Compact(&compact, raw); err != nil {
		return nil, err
	}
	var failure error
	out := scalar.ReplaceAllFunc(compact.Bytes(), func(token []byte) []byte {
		if failure != nil {
			return token
		}
		if token[0] != '"' {
			s := string(token)
			if !strings.ContainsAny(s, ".Ee") {
				if s == "-0" {
					return []byte("0")
				}
				return token
			}
			f, err := strconv.ParseFloat(s, 64)
			if err != nil || math.IsInf(f, 0) {
				failure = errors.New("invalid platform number")
				return nil
			}
			abs := math.Abs(f)
			format := byte('f')
			if abs != 0 && (abs < 1e-4 || abs >= 1e16) {
				format = 'e'
			}
			s = strconv.FormatFloat(f, format, -1, 64)
			if format == 'f' && !strings.Contains(s, ".") {
				s += ".0"
			}
			return []byte(s)
		}
		var value string
		if err := json.Unmarshal(token, &value); err != nil {
			failure = err
			return nil
		}
		data, err := compactJSON(value)
		if err != nil {
			failure = err
			return nil
		}
		var b bytes.Buffer
		for _, r := range string(data) {
			switch {
			case r < 127:
				b.WriteRune(r)
			case r <= 0xffff:
				fmt.Fprintf(&b, "\\u%04x", r)
			default:
				high, low := utf16.EncodeRune(r)
				fmt.Fprintf(&b, "\\u%04x\\u%04x", high, low)
			}
		}
		return b.Bytes()
	})
	return out, failure
}
