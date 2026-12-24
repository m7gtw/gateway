"""The fields a console module reads or writes, for the parity gate.

A small reader of TypeScript/TSX, standard library only. It drops comments,
string literals, regular expression literals, template text (keeping the
code of ${...}), JSX text (keeping the code of JSX attributes and {...}
children), TypeScript type declarations, type literals, type annotations and
the type arguments of a generic call (useState<{...}>(...)), and returns:

  fields       names used as a field: a property access (x.f, x?.f, x["f"]),
               an object or form key (f: value, "f": value), a destructured
               name (const { f } = x, ({ f }) => ...), in code that runs
  identifiers  every identifier of that code (a parent named only in a
               string, a comment, JSX text or a type does not count)

A string literal is a field use in exactly two places: as an object key
("f": value) and as the key of a bracket property access (x["f"],
x?.["f"]), where it stands for x.f. Anywhere else it is a value: an array
element (["page_size"] as much as ["a", "b"]), a call argument, a JSX
attribute value. A list of column names is data; a field it leads to is
counted where the code reads it.

It is a heuristic reader, not a parser: it knows enough of the grammar to
tell an object literal from a type literal, a property key from a type
annotation or a ternary's colon, a regex or a JSX tag from a division or a
comparison (by what precedes the / or <: after an operand it divides or
compares) and JSX text from the code around it. A < that does not read as a
whole JSX element (a type parameter <K extends X>, a cast) is read as code.
"""
import re

# Comments, strings and templates first, so a quote inside a comment or a
# comment marker inside a string ('src/*') is read in its own context. A /
# or a < is decided by what precedes it: a regex or a JSX element starts only
# where an expression can.
_SKIP_PARTS = r"""
    (?P<line>//[^\n]*)
  | (?P<block>/\*.*?\*/)
  | (?P<sq>'(?:\\.|[^'\\\n])*')
  | (?P<dq>"(?:\\.|[^"\\\n])*")
  | (?P<tpl>`)
  | (?P<slash>/)
  | (?P<lt><(?=[A-Za-z_$>]))
"""
_SKIP = re.compile(_SKIP_PARTS, re.S | re.X)
# The same inside ${...} or a JSX {...}, which the } that closes it ends.
_NESTED = re.compile(_SKIP_PARTS + r"| (?P<open>\{) | (?P<close>\})", re.S | re.X)
_REGEX = re.compile(r"/(?![/*])(?:\\.|\[(?:\\.|[^\]\\\n])*\]|[^/\\\n\[])+/[A-Za-z]*")
_TOKEN = re.compile(r"""
    (?P<id>[A-Za-z_$][\w$]*)
  | (?P<num>\d[\w.]*)
  | (?P<op>\?\.|=>|\.\.\.|\?\?|&&|\|\||[{}()\[\]:;,?.=<>&|!+\-*/%^~@#])
  | (?P<str>\x00(?P<sid>\d+)\x00)
""", re.X)
STATEMENT = {"export", "const", "let", "var", "function", "type", "interface", "import", "class", "return", "if", "for", "while", "async", "default"}
TYPE_LEADERS = {"as", "satisfies", "extends", "implements", "keyof", "typeof", "infer", "is"}
# Words an expression follows: after them a / opens a regex, a < a JSX
# element and a [ an array literal, not a property access.
EXPRESSION_WORDS = {"return", "case", "typeof", "in", "of", "await", "yield", "else", "do", "new",
                    "delete", "void", "throw", "instanceof", "default", "export"}
_EXPRESSION_AFTER = frozenset("(,=:[?{};&|!>+-*%~^")      # => ends in >
_WORD_CHARS = frozenset("abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789_$")
_TAG = re.compile(r"<\s*(/?)\s*([A-Za-z_$][\w$.:-]*)?")
_ATTRIBUTE = re.compile(r"\s*(?:(?P<name>[A-Za-z_$][\w$:.-]*)(?P<eq>\s*=\s*)?|(?P<end>/?>)|(?P<spread>\{))")
_CHILD = re.compile(r"[<{]")
_CHILD_TAG = re.compile(r"<\s*(?:[/>]|[A-Za-z_$])")


def _expression_starts(text, p):
    """Whether an expression can start at text[p], by the code before it:
    after an operator, an opening bracket or a keyword (return /x/, return
    <div>), not after an operand (a / b, f() / 2, a < b)."""
    j = p - 1
    while j >= 0 and text[j] in " \t\r\n":
        j -= 1
    if j < 0 or text[j] in _EXPRESSION_AFTER:
        return True
    if text[j] not in _WORD_CHARS:
        return False
    k = j
    while k >= 0 and text[k] in _WORD_CHARS:
        k -= 1
    return text[k + 1:j + 1] in EXPRESSION_WORDS


def _string(value, strings, out):
    strings.append(value)
    out.append(f" \x00{len(strings) - 1}\x00 ")


def _code(text, i, strings, out, nested=False):
    """Copies the code of text from i into out: comments, regexes and JSX
    text left out, each string replaced by a numbered placeholder (its value
    kept in strings), templates reduced to their ${...} code. nested: the
    code of a ${...} or a JSX {...}, which ends at the } that closes it;
    returns the index after that }, or None when the text ends first."""
    pattern = _NESTED if nested else _SKIP
    depth = 0
    while True:
        m = pattern.search(text, i)
        if not m:
            if nested:
                return None
            out.append(text[i:])
            return len(text)
        out.append(text[i:m.start()])
        group = m.lastgroup
        if group == "tpl":
            i = _template(text, m.end(), strings, out)
            continue
        if group in ("sq", "dq"):
            _string(m.group()[1:-1], strings, out)
        elif group == "slash":
            regex = _REGEX.match(text, m.start()) if _expression_starts(text, m.start()) else None
            if regex:
                out.append(" ")
                i = regex.end()
                continue
            out.append("/")
        elif group == "lt":
            element = []
            end = _jsx(text, m.start(), strings, element) if _expression_starts(text, m.start()) else None
            if end is not None:
                out.extend(element)
                i = end
                continue
            out.append("<")
        elif group == "open":
            depth += 1
            out.append("{")
        elif group == "close":
            if depth == 0:
                return m.end()
            depth -= 1
            out.append("}")
        else:
            out.append(" ")
        i = m.end()


def _template(text, i, strings, out):
    """Copies the code of a template literal's ${...} parts, from text[i]
    after the opening backtick; returns the index after the closing one."""
    n = len(text)
    while i < n:
        c = text[i]
        if c == "\\":
            i += 2
            continue
        if c == "`":
            out.append(" ")
            return i + 1
        if c == "$" and text[i + 1:i + 2] == "{":
            out.append(" ")
            j = _code(text, i + 2, strings, out, nested=True)
            out.append(" ")
            if j is None:
                return n
            i = j
            continue
        i += 1
    return n


def _jsx_expression(text, i, strings, out):
    """A JSX {...} from text[i], after its {: its code, braces kept; the
    index after the }, or None."""
    out.append("{")
    end = _code(text, i, strings, out, nested=True)
    out.append("}")
    return end


def _jsx_attributes(text, i, strings, out):
    """A JSX tag's attributes, from after its name: the index after its >
    or />, or None when they do not read as attributes."""
    while True:
        m = _ATTRIBUTE.match(text, i)
        if not m:
            return None
        i = m.end()
        if m.group("end"):
            out.append(m.group())
            return i
        if m.group("spread"):
            i = _jsx_expression(text, i, strings, out)
            if i is None:
                return None
            continue
        if m.group("name") == "extends":
            return None                                 # <K extends X>: a type parameter
        out.append(m.group())
        if not m.group("eq"):
            continue
        c = text[i:i + 1]
        if c in ("'", '"'):
            j = text.find(c, i + 1)
            if j < 0:
                return None
            _string(text[i + 1:j], strings, out)
            i = j + 1
        elif c == "{":
            i = _jsx_expression(text, i + 1, strings, out)
            if i is None:
                return None
        else:
            return None


def _jsx(text, p, strings, out):
    """A JSX element from the < at text[p]: copies its tags and the code of
    its attributes and {...} children into out, its text left out; returns
    the index after it, or None when it does not read as one whole element
    (a type parameter, a cast), which the caller then reads as code."""
    names, i = [], p
    while True:
        m = _TAG.match(text, i)
        closing, name = m.group(1), m.group(2) or ""
        if closing:
            j = text.find(">", m.end())
            if not names or names[-1] != name or j < 0 or text[m.end():j].strip():
                return None
            out.append(text[i:j + 1])
            names.pop()
            i = j + 1
        else:
            out.append(text[i:m.end()])
            i = _jsx_attributes(text, m.end(), strings, out)
            if i is None:
                return None
            if text[i - 2:i] != "/>":
                names.append(name)
        if not names:
            return i
        # Children: text up to a < (a tag) or a { (code).
        while True:
            child = _CHILD.search(text, i)
            if not child:
                return None
            out.append(" ")
            i = child.start()
            if text[i] == "<":
                break
            i = _jsx_expression(text, i + 1, strings, out)
            if i is None:
                return None
        if not _CHILD_TAG.match(text, i):
            return None


def _clean(text, strings):
    """Text with comments, regexes and JSX text removed, each string replaced
    by a numbered placeholder (its value kept in strings) and templates
    reduced to their ${...} code."""
    out = []
    _code(text, 0, strings, out)
    return "".join(out)


def _skip_balanced(tokens, i, open_, close):
    depth = 0
    while i < len(tokens):
        v = tokens[i][1]
        if v == open_:
            depth += 1
        elif v == close:
            depth -= 1
            if depth == 0:
                return i + 1
        i += 1
    return i


def _type_arguments_end(tokens, i):
    """tokens[i] is a < after a name: the index after the > that closes it
    when it reads as type arguments (nested <...>, brackets balanced, no ;
    && || ?? or = outside a bracket), else None. A comparison (a < b; i <
    n && ...) fails within its expression; the search is bounded."""
    depth = brackets = 0
    for j in range(i, min(len(tokens), i + 400)):
        v = tokens[j][1]
        if v == "<":
            depth += 1
        elif v == ">":
            depth -= 1
            if depth == 0:
                return j + 1
        elif v in ("(", "[", "{"):
            brackets += 1
        elif v in (")", "]", "}"):
            brackets -= 1
            if brackets < 0:
                return None
        elif brackets == 0 and v in (";", "&&", "||", "??", "="):
            return None
    return None


def _skip_type(tokens, i):
    """Skips a type expression starting at tokens[i]; returns where it ends:
    at depth 0 a , ) ] } ; = (not =>), or a { that follows a complete type
    (a function body)."""
    operand = False
    while i < len(tokens):
        kind, v = tokens[i]
        if v in (",", ")", "]", "}", ";") or v == "=":
            return i
        if v == "{":
            if operand:
                return i
            i = _skip_balanced(tokens, i, "{", "}")
            operand = True
            continue
        if v in ("(", "["):
            i = _skip_balanced(tokens, i, v, ")" if v == "(" else "]")
            operand = True
            continue
        if v == "<":
            i = _skip_balanced(tokens, i, "<", ">")
            operand = True
            continue
        operand = kind in ("id", "num", "str") or v == ">"
        if v in ("|", "&", "=>", ".", "?", ":") or (kind == "id" and v in TYPE_LEADERS):
            operand = False
        i += 1
    return i


def _skip_declaration(tokens, i):
    """Skips `type X = ...` or `interface X ... { ... }` from its keyword."""
    if tokens[i][1] == "interface":
        while i < len(tokens) and tokens[i][1] != "{":
            i += 1
        return _skip_balanced(tokens, i, "{", "}")
    i += 1
    depth = 0
    while i < len(tokens):
        v = tokens[i][1]
        if v in ("{", "(", "[", "<"):
            depth += 1
        elif v in ("}", ")", "]", ">"):
            depth -= 1
        elif depth <= 0 and (v == ";" or (tokens[i][0] == "id" and v in STATEMENT and i > 0 and tokens[i - 1][1] not in ("=", "|", "&", "<", ","))):
            return i
        i += 1
    return i


def _member_target(tokens, j):
    """Whether tokens[j], just before a [, ends an operand, so the [ reads a
    property (x["f"], f()["f"], x?.["f"], x!["f"]) rather than opening an
    array literal (= ["f"], (["f"]), return ["f"])."""
    if j < 0:
        return False
    kind, v = tokens[j]
    if v == "!":
        return j > 0 and _member_target(tokens, j - 1) and tokens[j - 1][1] != "!"
    if kind == "id":
        return v not in EXPRESSION_WORDS
    return kind in ("str", "num") or v in (")", "]", "?.")


def analyze(text):
    """(fields, identifiers) of one console module."""
    strings = []
    code = _clean(text, strings)
    tokens = []
    for m in _TOKEN.finditer(code):
        if m.group("id"):
            tokens.append(("id", m.group()))
        elif m.group("num"):
            tokens.append(("num", m.group()))
        elif m.group("op"):
            tokens.append(("op", m.group()))
        else:
            tokens.append(("str", strings[int(m.group("sid"))]))
    fields, idents = set(), set()
    stack = []          # per open bracket: [kind, pending ternaries, shorthand keys allowed]
    case = False
    i, n = 0, len(tokens)

    def top():
        return stack[-1][0] if stack else "block"

    while i < n:
        kind, v = tokens[i]
        prev = tokens[i - 1][1] if i else ";"
        prev_kind = tokens[i - 1][0] if i else "op"
        nxt = tokens[i + 1][1] if i + 1 < n else ""
        if kind == "id" and v in ("type", "interface") and i + 1 < n and tokens[i + 1][0] == "id" and prev in (";", "{", "}", "export", "declare"):
            i = _skip_declaration(tokens, i)
            continue
        if kind == "id" and v in ("as", "satisfies", "implements") and prev_kind != "op":
            i = _skip_type(tokens, i + 1)
            continue
        if v in ("&", "|") and nxt == "{" and top() != "obj":
            i = _skip_type(tokens, i + 1)
            continue
        if v == "<" and prev_kind == "id" and prev not in EXPRESSION_WORDS:
            # A generic call's type arguments (useState<{ a: number }>(...),
            # new Map<K, V>()) are a type position.
            end = _type_arguments_end(tokens, i)
            if end is not None and end < n and tokens[end][1] == "(":
                i = end
                continue
        if kind == "id" and v in ("case", "default"):
            case = True
        if v == ":":
            level = stack[-1] if stack else None
            if case and top() == "block":
                case = False                            # a switch label
            elif level is not None and level[1] > 0:
                level[1] -= 1                           # a ternary's colon
            elif top() == "obj" and (prev_kind in ("id", "str") or prev == "]"):
                pass                                    # a property key's colon
            else:
                i = _skip_type(tokens, i + 1)           # a type annotation
                continue
        if v == "?":
            if stack:
                stack[-1][1] += 1
        if v in ("(", "["):
            stack.append(["paren" if v == "(" else "bracket", 0, False])
        elif v == "{":
            obj = prev in ("=", "(", ",", "[", "return", "?", ":", "...", "??", "||", "&&", "!", "{", "const", "let", "var", "default")
            stack.append(["obj" if obj else "block", 0, prev in ("const", "let", "var", "(")])
        elif v in (")", "]", "}"):
            if stack:
                stack.pop()
        elif kind == "id":
            idents.add(v)
            if prev in (".", "?."):
                fields.add(v)
            elif top() == "obj" and prev in ("{", ","):
                if nxt == ":" or (stack[-1][2] and nxt in (",", "}", "=")):
                    fields.add(v)
        elif kind == "str":
            # A string is a field only as an object key or a bracket
            # property access; an array element is a value (module docstring).
            key = top() == "obj" and prev in ("{", ",") and nxt == ":"
            member = prev == "[" and nxt == "]" and _member_target(tokens, i - 2)
            if (key or member) and re.fullmatch(r"[A-Za-z_]\w*", v):
                fields.add(v)
                idents.add(v)
        i += 1
    return fields, idents


def _self_test():
    import sys
    import unittest

    console_fields = sys.modules[__name__]

    class ConsoleFields(unittest.TestCase):

        def test_identifiers_are_code_only(self):
            # The parent counts inside ${...}, never in a string, comment or type.
            cases = {
                "const s = `${cache_backend.pool_size}`;": True,
                "const s = 'cache_backend';": False,
                "// cache_backend\nconst x = 1;": False,
                "let v: cache_backend = y;": False,
                "const v = cache_backend.mode;": True,
                "const v = <p>Set cache_backend.mode in YAML</p>;": False,
                "const v = <p>Mode: {cache_backend.mode}</p>;": True,
                "const [s] = useState<{ cache_backend: number }>(null);": False,
                "const r = /cache_backend/;": False,
            }
            for code, want in cases.items():
                with self.subTest(code):
                    _, identifiers = console_fields.analyze(code)
                    self.assertEqual("cache_backend" in identifiers, want)

    suite = unittest.TestSuite([
        ConsoleFields('test_identifiers_are_code_only'),
    ])
    return 0 if unittest.TextTestRunner(verbosity=2).run(suite).wasSuccessful() else 1


if __name__ == "__main__":
    import sys

    if sys.argv[1:] == ["--self-test"]:
        raise SystemExit(_self_test())
