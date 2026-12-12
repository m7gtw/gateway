package publicfiles

import (
	"unicode"
	"unicode/utf8"
)

func digitGroup(s string, start int) (int, bool) {
	end := start
	for range 3 {
		r, n := utf8.DecodeRuneInString(s[end:])
		if !unicode.IsDigit(r) {
			return start, false
		}
		end += n
	}
	return end, true
}

func asciiDigit(r rune) bool  { return r >= '0' && r <= '9' }
func asciiLetter(r rune) bool { return r >= 'A' && r <= 'Z' || r >= 'a' && r <= 'z' }

// TaskIDs is shared by the tree and history gates. A numeric child may
// follow a separator; in a camel-case name only contiguous digits are used.
func TaskIDs(s string) []string {
	var matches []string
	scanTaskIDs(s, false, func(start, end int) bool { matches = append(matches, s[start:end]); return true })
	return matches
}

// FirstPlainTask returns a standalone tracker token in contributor guidance.
func FirstPlainTask(s string) (int, int) {
	start, end := -1, -1
	scanTaskIDs(s, true, func(a, b int) bool { start, end = a, b; return false })
	return start, end
}
func scanTaskIDs(s string, plainOnly bool, yield func(int, int) bool) {
	for i := 0; i < len(s); {
		r, n := utf8.DecodeRuneInString(s[i:])
		start := i
		i += n
		if r != 'F' && r != 't' && r != 'T' {
			continue
		}
		prev, _ := utf8.DecodeLastRuneInString(s[:start])
		if !plainOnly && r == 'F' && !Word(prev) && len(s)-i >= 2 && s[i:i+2] == "-T" {
			end, ok := digitGroup(s, i+2)
			if ok && end < len(s) && s[end] == '-' {
				i = end + 1
				if !yield(start, i) {
					return
				}
				continue
			}
		}
		if r != 'T' && r != 't' {
			continue
		}
		short, ok := digitGroup(s, i)
		if !ok {
			continue
		}
		plain := !asciiLetter(prev) && !asciiDigit(prev)
		camel := !plainOnly && prev >= 'a' && prev <= 'z' && r == 'T'
		if !plain && !camel {
			continue
		}
		childStart := short
		if plain && childStart < len(s) && (s[childStart] == '.' || s[childStart] == '_' || s[childStart] == '-') {
			childStart++
		}
		long, ok := digitGroup(s, childStart)
		if !ok {
			long = short
		}
		for _, end := range []int{long, short} {
			next, _ := utf8.DecodeRuneInString(s[end:])
			if plain && !asciiDigit(next) || camel && (next >= 'A' && next <= 'Z' || next == '_' || !Word(next)) {
				i = end
				if !yield(start, i) {
					return
				}
				break
			}
		}
	}
}
