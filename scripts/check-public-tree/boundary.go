package main

import (
	"regexp"
	"regexp/syntax"
	"strings"
	"unicode/utf8"

	"github.com/m7gtw/gateway/scripts/internal/publicfiles"
)

// Go's RE2 instruction for a word boundary uses ASCII. The public rules
// define words as Unicode letters, numbers and underscore. ASCII text uses
// the standard matcher directly; for other text, evaluate the same compiled
// program with that one empty-width condition changed.
type boundaryPattern struct {
	*regexp.Regexp
	candidate *regexp.Regexp
	program   *syntax.Prog
}

func boundary(source string) *boundaryPattern {
	re := regexp.MustCompile(source)
	tree, err := syntax.Parse(source, syntax.Perl)
	if err != nil {
		panic(err)
	}
	program, err := syntax.Compile(tree.Simplify())
	if err != nil {
		panic(err)
	}
	return &boundaryPattern{re, regexp.MustCompile(strings.ReplaceAll(source, `\b`, `(?:)`)), program}
}

func beforeRune(s string, pos int) rune {
	if pos == 0 {
		return -1
	}
	r, _ := utf8.DecodeLastRuneInString(s[:pos])
	return r
}
func nextRune(s string, pos int) (rune, int) {
	if pos == len(s) {
		return -1, 0
	}
	return utf8.DecodeRuneInString(s[pos:])
}

func contextAt(left, right rune) syntax.EmptyOp {
	flags := syntax.EmptyOpContext(left, right) &^ (syntax.EmptyWordBoundary | syntax.EmptyNoWordBoundary)
	if publicfiles.Word(left) != publicfiles.Word(right) {
		return flags | syntax.EmptyWordBoundary
	}
	return flags | syntax.EmptyNoWordBoundary
}

type position struct {
	pc    int64
	start int
}
type regexQueue struct {
	items      []position
	seen       []uint
	generation uint
}

func (q *regexQueue) add(p *syntax.Prog, pc int64, start int, flags syntax.EmptyOp) {
	for q.seen[pc] != q.generation {
		q.seen[pc] = q.generation
		inst := &p.Inst[pc]
		switch inst.Op {
		case syntax.InstFail:
			return
		case syntax.InstAlt, syntax.InstAltMatch:
			q.add(p, int64(inst.Out), start, flags)
			pc = int64(inst.Arg)
		case syntax.InstEmptyWidth:
			if uint32(flags)&inst.Arg != inst.Arg {
				return
			}
			pc = int64(inst.Out)
		case syntax.InstCapture, syntax.InstNop:
			pc = int64(inst.Out)
		default:
			q.items = append(q.items, position{pc, start})
			return
		}
	}
}

func (b *boundaryPattern) next(s string, pos int) []int {
	q := regexQueue{seen: make([]uint, len(b.program.Inst)), generation: 1}
	following := regexQueue{seen: make([]uint, len(b.program.Inst))}
	var result []int
	left := beforeRune(s, pos)
	for {
		r, width := nextRune(s, pos)
		if result == nil {
			q.add(b.program, int64(b.program.Start), pos, contextAt(left, r))
		}
		following.generation++
		next := rune(-1)
		if width > 0 {
			next, _ = nextRune(s, pos+width)
		}
		flags := contextAt(r, next)
		for _, state := range q.items {
			inst := &b.program.Inst[state.pc]
			if inst.Op == syntax.InstMatch {
				result = []int{state.start, pos}
				break // Later threads have lower priority than this match.
			}
			if width == 0 {
				continue
			}
			if inst.Op == syntax.InstRuneAny || inst.Op == syntax.InstRuneAnyNotNL && r != '\n' || (inst.Op == syntax.InstRune || inst.Op == syntax.InstRune1) && inst.MatchRune(r) {
				following.add(b.program, int64(inst.Out), state.start, flags)
			}
		}
		if width == 0 || result != nil && len(following.items) == 0 {
			return result
		}
		q.items = q.items[:0]
		q, following = following, q
		pos += width
		left = r
	}
}

func isASCII(s string) bool {
	for i := 0; i < len(s); i++ {
		if s[i] >= utf8.RuneSelf {
			return false
		}
	}
	return true
}
func (b *boundaryPattern) FindStringIndex(s string) []int {
	if isASCII(s) {
		return b.Regexp.FindStringIndex(s)
	}
	if !b.candidate.MatchString(s) {
		return nil
	}
	return b.next(s, 0)
}
func (b *boundaryPattern) MatchString(s string) bool { return b.FindStringIndex(s) != nil }
func (b *boundaryPattern) FindAllStringIndex(s string, n int) [][]int {
	if isASCII(s) {
		return b.Regexp.FindAllStringIndex(s, n)
	}
	if !b.candidate.MatchString(s) {
		return nil
	}
	var all [][]int
	for pos := 0; pos <= len(s) && (n < 0 || len(all) < n); {
		m := b.next(s, pos)
		if m == nil {
			break
		}
		all = append(all, m)
		pos = m[1]
		if pos == m[0] {
			_, width := nextRune(s, pos)
			if width == 0 {
				break
			}
			pos += width
		}
	}
	return all
}
