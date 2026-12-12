package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
)

// The documentation renderer reads literal JSON keys. Go's struct decoder
// also accepts case-insensitive aliases which could otherwise change the
// source used to verify a displayed digest or measurement.
func exactObject(raw []byte, dst any, names ...string) error {
	d := json.NewDecoder(bytes.NewReader(raw))
	start, err := d.Token()
	if err != nil || start != json.Delim('{') {
		return errors.New("expected benchmark object")
	}
	seen := map[string]bool{}
	for d.More() {
		token, err := d.Token()
		if err != nil {
			return err
		}
		key, ok := token.(string)
		if !ok || seen[key] {
			return fmt.Errorf("duplicate benchmark field %q", key)
		}
		seen[key] = true
		if slices.ContainsFunc(names, func(n string) bool { return key != n && strings.EqualFold(n, key) }) {
			return fmt.Errorf("invalid case in benchmark field %q", key)
		}
		var value json.RawMessage
		if err = d.Decode(&value); err != nil {
			return err
		}
	}
	return json.Unmarshal(raw, dst)
}
func (d *data) UnmarshalJSON(raw []byte) error {
	type wire data
	return exactObject(raw, (*wire)(d), "entrants", "reruns", "rerun")
}
func (e *entrant) UnmarshalJSON(raw []byte) error {
	type wire entrant
	return exactObject(raw, (*wire)(e), "id", "display", "status", "sources", "cells")
}
func (f *sourceFile) UnmarshalJSON(raw []byte) error {
	type wire sourceFile
	return exactObject(raw, (*wire)(f), "file", "sha256", "version", "measured_at", "box_health")
}
func (r *rerun) UnmarshalJSON(raw []byte) error {
	type wire rerun
	return exactObject(raw, (*wire)(r), "id", "section", "builds", "sources", "cells")
}
func (b *build) UnmarshalJSON(raw []byte) error {
	type wire build
	return exactObject(raw, (*wire)(b), "version")
}
