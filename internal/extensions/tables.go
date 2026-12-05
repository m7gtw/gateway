package extensions

import (
	"errors"
	"fmt"
)

// Table limits. wazero's memory ceiling covers linear memory only: a table
// may declare up to 2^27 entries and table.grow can go further, all in Go
// heap the page limit never sees. A plugin table must therefore declare a
// small minimum and maximum, and plugins run without the reference-types
// feature, so table.grow (and a second table) does not even compile: a
// table without a maximum then never grows. The indirect-function table a
// compiler emits fits easily.
const (
	maxTables       = 4
	maxTableEntries = 1 << 16
)

// errMalformed marks a binary that is not well-formed WebAssembly.
var errMalformed = errors.New("malformed module")

func leb(b []byte, i int) (uint64, int, error) {
	var v uint64
	for shift := 0; shift < 64; shift += 7 {
		if i >= len(b) {
			return 0, i, errMalformed
		}
		c := b[i]
		i++
		v |= uint64(c&0x7f) << shift
		if c < 0x80 {
			return v, i, nil
		}
	}
	return 0, i, errMalformed
}

// checkTables walks the binary's sections and refuses a table section with
// too many tables, a table without a maximum, or bounds above the cap. An
// imported table can never link (no host module exports one).
func checkTables(module []byte) error {
	if len(module) < 8 {
		return errMalformed
	}
	i := 8
	for i < len(module) {
		id := module[i]
		size, next, err := leb(module, i+1)
		if err != nil || size > uint64(len(module)-next) { // #nosec G115 -- leb returns next <= len(module)
			return errMalformed
		}
		end := next + int(size) // #nosec G115 -- size <= len(module)-next, checked above
		body := module[next:end]
		i = end
		if id != 4 {
			continue
		}
		count, j, err := leb(body, 0)
		if err != nil || count > maxTables {
			return fmt.Errorf("at most %d tables", maxTables)
		}
		for range count {
			if j+2 > len(body) {
				return errMalformed
			}
			flags := body[j+1]
			j += 2
			if flags != 0x00 && flags != 0x01 {
				return errors.New("table limits must be 32-bit")
			}
			var lo, hi uint64
			if lo, j, err = leb(body, j); err != nil {
				return err
			}
			if flags == 0x01 {
				if hi, j, err = leb(body, j); err != nil {
					return err
				}
			}
			if lo > maxTableEntries || hi > maxTableEntries {
				return fmt.Errorf("table bounds must be at most %d entries", maxTableEntries)
			}
		}
	}
	return nil
}
