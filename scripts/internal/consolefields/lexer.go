// Package consolefields finds field accesses in the console's TypeScript and TSX.
package consolefields

import (
	"strings"
	"unicode"
	"unicode/utf8"
)

type token struct {
	kind byte // i identifier, n number, s string, o operator
	text string
}

type lexer struct {
	source string
	tokens []token
}

func identStart(c byte) bool {
	return c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c == '_' || c == '$'
}

func digit(c byte) bool { return c >= '0' && c <= '9' }

func (l *lexer) peek(i int) byte {
	if i < len(l.source) {
		return l.source[i]
	}
	return 0
}

func (l *lexer) word(i int, extra string) int {
	for i < len(l.source) {
		c := l.source[i]
		if identStart(c) || digit(c) || strings.IndexByte(extra, c) >= 0 {
			i++
			continue
		}
		if c >= utf8.RuneSelf {
			r, n := utf8.DecodeRuneInString(l.source[i:])
			if unicode.IsLetter(r) || unicode.IsNumber(r) {
				i += n
				continue
			}
		}
		break
	}
	return i
}

func (l *lexer) spaces(i int) int {
	for i < len(l.source) {
		r, width := utf8.DecodeRuneInString(l.source[i:])
		if !unicode.IsSpace(r) && r != 0xfeff && (r < 0x1c || r > 0x1f) {
			break
		}
		i += width
	}
	return i
}

func expressionWord(word string) bool {
	switch word {
	case "return", "case", "typeof", "in", "of", "await", "yield", "else", "do", "new", "delete", "void", "throw", "instanceof", "default", "export":
		return true
	}
	return false
}

func (l *lexer) startsExpression(i int) bool {
	j := i - 1
	for j >= 0 && strings.IndexByte(" \t\r\n", l.source[j]) >= 0 {
		j--
	}
	if j < 0 || strings.IndexByte("(,=:[?{};&|!>+-*%~^", l.source[j]) >= 0 {
		return true
	}
	k := j
	for k >= 0 && (identStart(l.source[k]) || digit(l.source[k])) {
		k--
	}
	return expressionWord(l.source[k+1 : j+1])
}

func (l *lexer) quoted(i int) int {
	q := l.source[i]
	for j := i + 1; j < len(l.source); j++ {
		switch l.source[j] {
		case '\\':
			j++
		case '\n':
			return -1
		default:
			if l.source[j] == q {
				return j + 1
			}
		}
	}
	return -1
}

// regexEnd recognizes slash-delimited regex literals including character classes.
func (l *lexer) regexEnd(i int) int {
	class := false
	for j := i + 1; j < len(l.source); j++ {
		switch l.source[j] {
		case '\\':
			j++
		case '\n':
			return -1
		case '[':
			class = true
		case ']':
			class = false
		case '/':
			if !class {
				for j++; j < len(l.source) && (l.source[j] >= 'a' && l.source[j] <= 'z' || l.source[j] >= 'A' && l.source[j] <= 'Z'); j++ {
				}
				return j
			}
		}
	}
	return -1
}

func (l *lexer) add(kind byte, s string) { l.tokens = append(l.tokens, token{kind, s}) }

// code emits tokens up to the matching } when nested inside JSX or a template.
func (l *lexer) code(i int, nested bool) int {
	depth := 0
	for i < len(l.source) {
		c := l.source[i]
		switch {
		case identStart(c), digit(c):
			kind := byte('i')
			extra := ""
			if digit(c) {
				kind = 'n'
				extra = "."
			}
			j := l.word(i+1, extra)
			l.add(kind, l.source[i:j])
			i = j
			continue
		case c == '/' && l.peek(i+1) == '/':
			j := strings.IndexByte(l.source[i+2:], '\n')
			if j < 0 {
				i = len(l.source)
			} else {
				i += 2 + j
			}
			continue
		case c == '/' && l.peek(i+1) == '*':
			if j := strings.Index(l.source[i+2:], "*/"); j >= 0 {
				i += j + 4
				continue
			}
		case c == '/' && l.startsExpression(i):
			if j := l.regexEnd(i); j > 0 {
				i = j
				continue
			}
		case c == '"' || c == '\'':
			if j := l.quoted(i); j > 0 {
				l.add('s', l.source[i+1:j-1])
				i = j
				continue
			}
		case c == 0x60:
			i = l.template(i + 1)
			continue
		case c == '<' && (identStart(l.peek(i+1)) || l.peek(i+1) == '>') && l.startsExpression(i):
			mark := len(l.tokens)
			if end := l.element(i); end > 0 {
				i = end
				continue
			}
			l.tokens = l.tokens[:mark] // a generic arrow or a cast
		case c == '{':
			depth++
		case c == '}':
			if nested && depth == 0 {
				return i + 1
			}
			depth--
		}
		if strings.IndexByte("{}()[]:;,?.=<>&|!+-*/%^~@#", c) >= 0 {
			j := i + 1
			for _, op := range []string{"?.", "=>", "...", "??", "&&", "||"} {
				if op[0] == c && strings.HasPrefix(l.source[i:], op) {
					j = i + len(op)
					break
				}
			}
			l.add('o', l.source[i:j])
			i = j
		} else {
			i++
		}
	}
	if nested {
		return -1
	}
	return i
}

func (l *lexer) template(i int) int {
	for i < len(l.source) {
		switch l.source[i] {
		case '\\':
			i += 2
			continue
		case 0x60:
			return i + 1
		case '$':
			if l.peek(i+1) == '{' {
				i = l.code(i+2, true)
				if i < 0 {
					return len(l.source)
				}
				continue
			}
		}
		i++
	}
	return i
}

func (l *lexer) jsxCode(i int) int {
	l.add('o', "{")
	end := l.code(i+1, true)
	l.add('o', "}")
	return end
}

// tagTokens emits names and punctuation from a tag or attribute, preserving
// member accesses and qualified names while excluding the surrounding JSX text.
func (l *lexer) tagTokens(i, j int) {
	for i < j {
		if identStart(l.source[i]) {
			end := l.word(i+1, "")
			l.add('i', l.source[i:end])
			i = end
		} else {
			l.add('o', l.source[i:i+1])
			i++
		}
	}
}

func (l *lexer) attributes(i int) int {
	for {
		i = l.spaces(i)
		switch c := l.peek(i); {
		case c == '/':
			if l.peek(i+1) != '>' {
				return -1
			}
			l.add('o', "/")
			l.add('o', ">")
			return i + 2
		case c == '>':
			l.add('o', ">")
			return i + 1
		case c == '{':
			i = l.jsxCode(i)
		case identStart(c):
			j := l.word(i+1, ":.-")
			if l.source[i:j] == "extends" {
				return -1
			}
			l.tagTokens(i, j)
			i = l.spaces(j)
			if l.peek(i) != '=' {
				continue
			}
			l.add('o', "=")
			i = l.spaces(i + 1)
			switch q := l.peek(i); q {
			case '"', '\'':
				end := strings.IndexByte(l.source[i+1:], q)
				if end < 0 {
					return -1
				}
				l.add('s', l.source[i+1:i+1+end])
				i += 2 + end
			case '{':
				i = l.jsxCode(i)
			default:
				return -1
			}
		default:
			return -1
		}
		if i < 0 {
			return -1
		}
	}
}

func (l *lexer) element(i int) int {
	var names []string
	for {
		l.add('o', "<")
		i = l.spaces(i + 1)
		closing := l.peek(i) == '/'
		if closing {
			l.add('o', "/")
			i = l.spaces(i + 1)
		}
		j := i
		if identStart(l.peek(i)) {
			j = l.word(i+1, ".:-")
			l.tagTokens(i, j)
		}
		name := l.source[i:j]
		if closing {
			j = l.spaces(j)
			if len(names) == 0 || names[len(names)-1] != name || l.peek(j) != '>' {
				return -1
			}
			l.add('o', ">")
			names = names[:len(names)-1]
			i = j + 1
		} else {
			i = l.attributes(j)
			if i < 0 {
				return -1
			}
			if l.source[i-2:i] != "/>" {
				names = append(names, name)
			}
		}
		if len(names) == 0 {
			return i
		}
		for {
			pos := strings.IndexAny(l.source[i:], "<{")
			if pos < 0 {
				return -1
			}
			i += pos
			if l.source[i] == '<' {
				c := l.peek(l.spaces(i + 1))
				if !(c == '/' || c == '>' || identStart(c)) {
					return -1
				}
				break
			}
			i = l.jsxCode(i)
			if i < 0 {
				return -1
			}
		}
	}
}
