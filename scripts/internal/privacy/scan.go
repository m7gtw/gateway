// Package privacy shares the protected scanners' pattern engine and file decoding.
package privacy

import (
	"bytes"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/dlclark/regexp2"
	"github.com/m7gtw/gateway/scripts/internal/publicfiles"
)

var printable = regexp.MustCompile("[ -~]{8,}")

const MatchLimit = 250 * time.Millisecond

func Compile(source string, opts regexp2.RegexOptions, limit time.Duration) (*regexp2.Regexp, error) {
	if opts&regexp2.Debug != 0 {
		return nil, errors.New("private regex diagnostics are disabled")
	}
	pattern, err := pythonPattern(source)
	if err != nil {
		return nil, err
	}
	re, err := regexp2.Compile(pattern, opts)
	if err != nil {
		return nil, errors.New("invalid private regular expression")
	}
	re.MatchTimeout = limit
	return re, nil
}

// The protected rules use Python's Unicode words (letters, numbers and
// underscore), including for the zero-width assertions beside those words.
// The regex engine's default also counts marks and connector punctuation.
const word = `[\p{L}\p{N}_]`
const boundary = "(?:(?<!" + word + ")(?=" + word + ")|(?<=" + word + ")(?!" + word + "))"
const nonBoundary = "(?:(?<!" + word + ")(?!" + word + ")|(?<=" + word + ")(?=" + word + "))"

// When a negated shortcut appears alongside other members of a bracket
// expression it cannot be replaced by another bracket expression. Emit
// its disjoint rune ranges on first use. Regexes for the usual cases need
// neither enumeration nor the resulting larger class.
func complement(contains func(rune) bool) string {
	var out strings.Builder
	put := func(r rune) {
		if r < 0x80 {
			fmt.Fprintf(&out, `\x%02x`, r)
		} else {
			out.WriteRune(r)
		}
	}
	start := rune(-1)
	for r := rune(0); r <= utf8.MaxRune+1; r++ {
		member := r <= utf8.MaxRune && utf8.ValidRune(r) && !contains(r)
		if member && start < 0 {
			start = r
		}
		if !member && start >= 0 {
			put(start)
			if end := r - 1; end != start {
				out.WriteByte('-')
				put(end)
			}
			start = -1
		}
	}
	return out.String()
}

var nonWordMembers = sync.OnceValue(func() string { return complement(publicfiles.Word) })
var nonSpaceMembers = sync.OnceValue(func() string {
	return complement(func(r rune) bool { return unicode.IsSpace(r) || r >= 0x1c && r <= 0x1f })
})

// The matcher's debug flag can write pattern and input diagnostics directly
// to stdout. Python policy files do not have this inline option.
func debugOption(group string) bool {
	for _, r := range group {
		switch r {
		case 'd', 'D':
			return true
		case '+', '-', 'i', 'I', 'm', 'M', 'n', 'N', 's', 'S', 'x', 'X', 'u', 'U', 'r', 'R', 'e', 'E', 'c', 'C':
			continue
		default:
			return false
		}
	}
	return false
}

func pythonPattern(pattern string) (string, error) {
	var b strings.Builder
	inside := false
	firstClassByte := -1
	for i := 0; i < len(pattern); {
		switch {
		case pattern[i] == '\\' && i+1 < len(pattern):
			switch {
			case !inside && pattern[i+1] == 'b':
				b.WriteString(boundary)
			case !inside && pattern[i+1] == 'B':
				b.WriteString(nonBoundary)
			case !inside && pattern[i+1] == 'w':
				b.WriteString(word)
			case inside && pattern[i+1] == 'w':
				b.WriteString(`\p{L}\p{N}_`)
			case inside && pattern[i+1] == 'W':
				b.WriteString(nonWordMembers())
			case !inside && pattern[i+1] == 'W':
				b.WriteString(`[^\p{L}\p{N}_]`)
			case !inside && pattern[i+1] == 'Z':
				b.WriteString(`\z`)
			case !inside && pattern[i+1] == 's':
				b.WriteString(`[\s\x1c-\x1f]`)
			case inside && pattern[i+1] == 's':
				b.WriteString(`\s\x1c-\x1f`)
			case inside && pattern[i+1] == 'S':
				b.WriteString(nonSpaceMembers())
			case !inside && pattern[i+1] == 'S':
				b.WriteString(`[^\s\x1c-\x1f]`)
			default:
				b.WriteString(pattern[i : i+2])
			}
			i += 2
		case !inside && strings.HasPrefix(pattern[i:], "(?") && debugOption(pattern[i+2:]):
			return "", errors.New("private regex diagnostics are disabled")
		case !inside && strings.HasPrefix(pattern[i:], "(?P<"):
			b.WriteString("(?<")
			i += 4
		case !inside && strings.HasPrefix(pattern[i:], "(?P="):
			name, _, ok := strings.Cut(pattern[i+4:], ")")
			if !ok || name == "" {
				return "", errors.New("invalid private group reference")
			}
			b.WriteString(`\k<`)
			b.WriteString(name)
			b.WriteByte('>')
			i += len(name) + 5
		default:
			if !inside && pattern[i] == '[' {
				inside = true
				firstClassByte = i + 1
				if firstClassByte < len(pattern) && pattern[firstClassByte] == '^' {
					firstClassByte++
				}
			}
			if inside && pattern[i] == ']' && i != firstClassByte {
				inside = false
			}
			b.WriteByte(pattern[i])
			i++
		}
	}
	return b.String(), nil
}

func Match(re *regexp2.Regexp, s string) (bool, error) {
	yes, err := re.MatchString(s)
	if err != nil {
		return false, errors.New("private regular expression exceeded its evaluation budget")
	}
	return yes, nil
}
func ReadList(env func(string) string, fileKey, textKey string) (string, string, error) {
	if name := env(fileKey); name != "" {
		resolved, err := filepath.EvalSymlinks(name)
		if errors.Is(err, fs.ErrNotExist) {
			return "", "", nil
		}
		if err != nil {
			return "", "", errors.New("cannot resolve the configured private list")
		}
		root, err := os.OpenRoot(filepath.Dir(resolved))
		if err != nil {
			return "", "", errors.New("cannot open the configured private list")
		}
		defer root.Close()
		b, regular, err := publicfiles.Read(root, filepath.Base(resolved))
		if err != nil {
			return "", "", errors.New("cannot read the configured private list")
		}
		if !regular {
			return "", "", nil
		}
		if !utf8.Valid(b) {
			return "", "", errors.New("the configured private list must be UTF-8")
		}
		return string(b), fileKey, nil
	}
	if list := env(textKey); list != "" {
		return list, textKey, nil
	}
	return "", "", nil
}
func Text(b []byte) string {
	if bytes.IndexByte(b[:min(8192, len(b))], 0) >= 0 {
		return string(bytes.Join(printable.FindAll(b, -1), []byte{'\n'}))
	}
	if utf8.Valid(b) {
		return string(b)
	}
	var text strings.Builder
	for _, c := range b {
		text.WriteRune(rune(c))
	}
	return text.String()
}

type Glob string

func PathGlob(g string) (Glob, error) {
	// Slash is an ordinary character in policy wildcards.
	g = strings.NewReplacer("\\", "\\\\", "/", "\x00", "[!", "[^").Replace(g)
	if _, err := path.Match(g, ""); err != nil {
		return "", errors.New("malformed path glob")
	}
	return Glob(g), nil
}
func (g Glob) Matches(rel string) bool {
	ok, _ := path.Match(string(g), strings.ReplaceAll(rel, "/", "\x00"))
	return ok
}
func Display(path string, redact bool, index int) string {
	if redact {
		return fmt.Sprintf("[redacted file %d]", index+1)
	}
	if strings.ContainsAny(path, "\n\r\t\x1b") {
		return fmt.Sprintf("%q", path)
	}
	return path
}
