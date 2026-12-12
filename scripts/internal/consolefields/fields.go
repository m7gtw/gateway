package consolefields

import (
	"slices"
	"unicode"
	"unicode/utf8"
)

type Uses struct {
	Fields      map[string]bool
	Identifiers map[string]bool
}

type tokens []token

func (ts tokens) at(i int) token {
	if i < 0 {
		return token{'o', ";"}
	}
	if i >= len(ts) {
		return token{}
	}
	return ts[i]
}

func (ts tokens) balanced(i int, open, close string) int {
	depth := 0
	for ; i < len(ts); i++ {
		switch ts[i].text {
		case open:
			depth++
		case close:
			depth--
			if depth == 0 {
				return i + 1
			}
		}
	}
	return i
}

func (ts tokens) typeArgs(i int) int {
	depth, brackets := 0, 0
	for j := i; j < min(i+400, len(ts)); j++ {
		switch ts[j].text {
		case "<":
			depth++
		case ">":
			depth--
			if depth == 0 {
				return j + 1
			}
		case "(", "[", "{":
			brackets++
		case ")", "]", "}":
			brackets--
			if brackets < 0 {
				return -1
			}
		case ";", "&&", "||", "??", "=":
			if brackets == 0 {
				return -1
			}
		}
	}
	return -1
}

func (ts tokens) skipType(i int) int {
	operand := false
	for i < len(ts) {
		t := ts[i]
		switch t.text {
		case ",", ")", "]", "}", ";", "=":
			return i
		case "{":
			if operand {
				return i
			}
			i = ts.balanced(i, "{", "}")
		case "[":
			i = ts.balanced(i, "[", "]")
		case "(":
			i = ts.balanced(i, "(", ")")
		case "<":
			i = ts.balanced(i, "<", ">")
		default:
			operand = t.kind == 'i' || t.kind == 'n' || t.kind == 's' || t.text == ">"
			if oneOf(t.text, "|", "&", "=>", ".", "?", ":") || t.kind == 'i' && oneOf(t.text, "as", "satisfies", "extends", "implements", "keyof", "typeof", "infer", "is") {
				operand = false
			}
			i++
			continue
		}
		operand = true
	}
	return i
}

func oneOf(v string, choices ...string) bool { return slices.Contains(choices, v) }

func (ts tokens) declaration(i int) int {
	if ts[i].text == "interface" {
		for i < len(ts) && ts[i].text != "{" {
			i++
		}
		return ts.balanced(i, "{", "}")
	}
	depth := 0
	for i++; i < len(ts); i++ {
		t := ts[i]
		switch t.text {
		case "{", "(", "[", "<":
			depth++
		case "}", ")", "]", ">":
			depth--
		default:
			statement := t.kind == 'i' && oneOf(t.text, "export", "const", "let", "var", "function", "type", "interface", "import", "class", "return", "if", "for", "while", "async", "default")
			if depth <= 0 && (t.text == ";" || statement && !oneOf(ts.at(i-1).text, "=", "|", "&", "<", ",")) {
				return i
			}
		}
	}
	return i
}

func (ts tokens) memberTarget(i int) bool {
	if i < 0 {
		return false
	}
	t := ts[i]
	if t.text == "!" {
		return i > 0 && ts[i-1].text != "!" && ts.memberTarget(i-1)
	}
	switch t.kind {
	case 'i':
		return !expressionWord(t.text)
	case 's', 'n':
		return true
	}
	return oneOf(t.text, ")", "]", "?.")
}

func quotedField(name string) bool {
	if name == "" || !identStart(name[0]) || name[0] == '$' {
		return false
	}
	for _, r := range name[1:] {
		if r != '_' && !unicode.IsLetter(r) && !unicode.IsNumber(r) {
			return false
		}
	}
	return utf8.ValidString(name)
}

type scope struct {
	kind      string
	ternaries int
	shorthand bool
}

// Analyze returns identifiers used in executable code and the subset read or
// written as fields. A field name in a type, example string or JSX text is
// insufficient evidence that a setting can be controlled through the console.
func Analyze(source string) Uses {
	l := lexer{source: source}
	l.code(0, false)
	ts := tokens(l.tokens)
	result := Uses{map[string]bool{}, map[string]bool{}}
	stack := []scope{{kind: "block"}}
	switchLabel := false
	for i := 0; i < len(ts); {
		t := ts[i]
		v := t.text
		prev, next := ts.at(i-1), ts.at(i+1)
		level := &stack[len(stack)-1]
		switch {
		case t.kind == 'i' && oneOf(v, "type", "interface") && next.kind == 'i' && oneOf(prev.text, ";", "{", "}", "export", "declare"):
			i = ts.declaration(i)
			continue
		case t.kind == 'i' && oneOf(v, "as", "satisfies", "implements") && prev.kind != 'o', oneOf(v, "&", "|") && next.text == "{" && level.kind != "obj":
			i = ts.skipType(i + 1)
			continue
		case v == "<" && prev.kind == 'i' && !expressionWord(prev.text):
			if end := ts.typeArgs(i); end >= 0 && ts.at(end).text == "(" {
				i = end
				continue
			}
		}
		if t.kind == 'i' && oneOf(v, "case", "default") {
			switchLabel = true
		}
		switch v {
		case ":":
			switch {
			case switchLabel && level.kind == "block":
				switchLabel = false
			case level.ternaries > 0:
				level.ternaries--
			case level.kind == "obj" && (prev.kind == 'i' || prev.kind == 's' || prev.text == "]"):
			default:
				i = ts.skipType(i + 1)
				continue
			}
		case "?":
			if len(stack) > 1 {
				level.ternaries++
			}
		case "(", "[":
			stack = append(stack, scope{kind: v})
		case "{":
			s := scope{kind: "block"}
			if oneOf(prev.text, "=", "(", ",", "[", "return", "?", ":", "...", "??", "||", "&&", "!", "{", "const", "let", "var", "default") {
				s.kind = "obj"
				s.shorthand = oneOf(prev.text, "const", "let", "var", "(")
			}
			stack = append(stack, s)
		case ")", "]", "}":
			if len(stack) > 1 {
				stack = stack[:len(stack)-1]
			}
		}
		switch t.kind {
		case 'i':
			result.Identifiers[v] = true
			if oneOf(prev.text, ".", "?.") || level.kind == "obj" && oneOf(prev.text, "{", ",") && (next.text == ":" || level.shorthand && oneOf(next.text, ",", "}", "=")) {
				result.Fields[v] = true
			}
		case 's':
			key := level.kind == "obj" && oneOf(prev.text, "{", ",") && next.text == ":"
			member := prev.text == "[" && next.text == "]" && ts.memberTarget(i-2)
			if (key || member) && quotedField(v) {
				result.Fields[v] = true
				result.Identifiers[v] = true
			}
		}
		i++
	}
	return result
}
